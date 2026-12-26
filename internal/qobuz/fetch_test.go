package qobuz_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/davidetoniatti/qoget/internal/qobuz"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

// slowServer serves one track, holding back the first answer on the given path until the
// client has gone away. It counts the requests that path gets.
func slowServer(t *testing.T, slowPath string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == slowPath && requests.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		if r.URL.Path == "/track/getFileUrl" {
			qobuztest.WriteJSON(w, http.StatusOK, map[string]any{
				"url": server.URL + "/stream", "format_id": int(qobuz.FormatFLAC),
			})
			return
		}
		_, _ = w.Write([]byte("fLaC"))
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// A request that ran out of its own time is the network having a bad minute. It carries the
// same context.DeadlineExceeded as a caller who has stopped waiting, and is not that.
func TestFetchRepeatsARequestThatTimedOut(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		opts qobuz.Options
	}{
		{"the API call", "/track/getFileUrl", qobuz.Options{Timeout: 200 * time.Millisecond}},
		{"the header of the stream", "/stream", qobuz.Options{StreamTimeout: 200 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, requests := slowServer(t, tc.path)
			opts := tc.opts
			opts.APIURL, opts.AuthToken = server.URL, "token"
			opts.AppID, opts.Secrets = "798273057", []string{"s"}
			opts.RetryWait = time.Millisecond

			path := filepath.Join(t.TempDir(), "01 - First Song.flac")
			_, err := qobuz.New(opts).Fetch(context.Background(), "10000001", qobuz.FormatFLAC, path, nil)
			if err != nil {
				t.Errorf("Fetch: %v", err)
			}
			if got := requests.Load(); got != 2 {
				t.Errorf("%s was requested %d times, want 2", tc.path, got)
			}
		})
	}
}

// Whatever the caller's context ends on, a request or the wait before the next one, nothing
// more is asked of Qobuz.
func TestFetchStopsWithItsCaller(t *testing.T) {
	t.Run("during a request", func(t *testing.T) {
		server, requests := slowServer(t, "/stream")
		client := qobuz.New(qobuz.Options{
			APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"s"},
			RetryWait: time.Millisecond,
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		path := filepath.Join(t.TempDir(), "01 - First Song.flac")
		_, err := client.Fetch(ctx, "10000001", qobuz.FormatFLAC, path, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Fetch error = %v, want context.DeadlineExceeded", err)
		}
		if err != nil && strings.Contains(err.Error(), "gave up after") {
			t.Errorf("Fetch error = %v, want no attempts spent after the caller left", err)
		}
		if got := requests.Load(); got != 1 {
			t.Errorf("the stream was requested %d times, want 1", got)
		}
	})

	t.Run("during the wait", func(t *testing.T) {
		stub := qobuztest.New(exampleAlbum())
		stub.StreamFailures = 10
		client := stub.Start(t, qobuz.Options{AuthToken: "token", RetryWait: time.Minute})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		started := time.Now()
		path := filepath.Join(t.TempDir(), "01 - First Song.flac")
		_, err := client.Fetch(ctx, "10000001", qobuz.FormatFLAC, path, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Fetch error = %v, want context.DeadlineExceeded", err)
		}
		if took := time.Since(started); took > 30*time.Second {
			t.Errorf("Fetch returned after %v, want it to leave the wait at once", took)
		}
		if got := stub.Count("/stream/10000001.flac"); got != 1 {
			t.Errorf("the stream was requested %d times, want 1", got)
		}
	})
}

// fileURLServer answers every getFileUrl with a stream of the format asked for, except the
// ones answer takes over by returning true. It records the formats requested, in order.
func fileURLServer(t *testing.T, answer func(attempt int, w http.ResponseWriter, query url.Values) bool) (*httptest.Server, func() []int) {
	t.Helper()
	var mu sync.Mutex
	var formats []int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/track/getFileUrl" {
			_, _ = w.Write([]byte("fLaC"))
			return
		}
		format := qobuztest.MustAtoi(r.URL.Query().Get("format_id"))
		mu.Lock()
		formats = append(formats, format)
		attempt := len(formats)
		mu.Unlock()
		if answer(attempt, w, r.URL.Query()) {
			return
		}
		qobuztest.WriteJSON(w, http.StatusOK, map[string]any{"url": server.URL + "/stream", "format_id": format})
	}))
	t.Cleanup(server.Close)
	return server, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(formats)
	}
}

func refuse(w http.ResponseWriter, status int) bool {
	qobuztest.WriteJSON(w, status, map[string]any{"status": "error", "code": status, "message": "no"})
	return true
}

// A server having a bad minute has said nothing about the quality, so the next request is for
// the same one. Settling for less would leave a 16-bit file in a folder named for 24.
func TestFetchKeepsTheQualityThroughAPassingFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(w http.ResponseWriter, query url.Values) bool
	}{
		{"503", func(w http.ResponseWriter, _ url.Values) bool { return refuse(w, http.StatusServiceUnavailable) }},
		{"429", func(w http.ResponseWriter, _ url.Values) bool { return refuse(w, http.StatusTooManyRequests) }},
		{"408", func(w http.ResponseWriter, _ url.Values) bool { return refuse(w, http.StatusRequestTimeout) }},
		{"connection cut", func(http.ResponseWriter, url.Values) bool { panic(http.ErrAbortHandler) }},
		{"timeout", func(http.ResponseWriter, url.Values) bool { time.Sleep(400 * time.Millisecond); return true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, formats := fileURLServer(t, func(attempt int, w http.ResponseWriter, query url.Values) bool {
				switch {
				case attempt == 1:
					return tc.fail(w, query)
				case !qobuztest.SignedWith(query, "good"):
					// The second secret would hide the failure behind a refused signature.
					return refuse(w, http.StatusBadRequest)
				}
				return false
			})
			client := qobuz.New(qobuz.Options{
				APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"good", "bad"},
				Timeout: 200 * time.Millisecond, RetryWait: time.Millisecond,
			})

			path := filepath.Join(t.TempDir(), "01 - First Song.flac")
			file, err := client.Fetch(context.Background(), "10000001", qobuz.FormatHiRes, path, nil)
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if file.Format != qobuz.FormatHiRes {
				t.Errorf("format = %s, want %s", file.Format, qobuz.FormatHiRes)
			}
			if got := formats(); !slices.Equal(got, []int{27, 27}) {
				t.Errorf("formats requested = %v, want [27 27]", got)
			}
		})
	}
}

// A server that fails on every attempt at one quality may still serve the next one down. A
// refusal to take more requests, a 429, says nothing about the quality.
func TestFetchLowersTheQualityOnlyWhenEveryAttemptFails(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noFallback bool
		statuses   []int // answered in turn, then every request succeeds
		want       []int
		wantErr    bool
	}{
		{"every attempt", false, []int{500, 500, 500}, []int{27, 27, 27, 7}, false},
		{"a passing failure one quality down", false, []int{500, 500, 500, 503}, []int{27, 27, 27, 7, 7}, false},
		{"all but the last attempt", false, []int{500, 500}, []int{27, 27, 27}, false},
		{"no fallback", true, []int{500, 500, 500}, []int{27, 27, 27}, true},
		{"too many requests", false, []int{429, 500, 429}, []int{27, 27, 27}, true},
		{"every quality", false, slices.Repeat([]int{500}, 9), []int{27, 27, 27, 7, 7, 7, 6, 6, 6}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, formats := fileURLServer(t, func(attempt int, w http.ResponseWriter, _ url.Values) bool {
				return attempt <= len(tc.statuses) && refuse(w, tc.statuses[attempt-1])
			})
			client := qobuz.New(qobuz.Options{
				APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"s"},
				NoFallback: tc.noFallback, RetryWait: time.Millisecond,
			})

			path := filepath.Join(t.TempDir(), "01 - First Song.flac")
			file, err := client.Fetch(context.Background(), "10000001", qobuz.FormatHiRes, path, nil)
			if (err != nil) != tc.wantErr {
				t.Errorf("Fetch error = %v, want one: %v", err, tc.wantErr)
			}
			if err == nil && int(file.Format) != tc.want[len(tc.want)-1] {
				t.Errorf("format = %s, want the last one requested of %v", file.Format, tc.want)
			}
			if got := formats(); !slices.Equal(got, tc.want) {
				t.Errorf("formats requested = %v, want %v", got, tc.want)
			}
		})
	}
}

// The other half of the rule: an answer about the quality does lower it.
func TestFileURLFallsBackWhenTheQualityIsNotAvailable(t *testing.T) {
	server, formats := fileURLServer(t, func(_ int, w http.ResponseWriter, query url.Values) bool {
		if query.Get("format_id") != "27" {
			return false
		}
		qobuztest.WriteJSON(w, http.StatusOK, map[string]any{"format_id": 27})
		return true
	})
	client := qobuz.New(qobuz.Options{
		APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"s"},
	})

	file, err := client.FileURL(context.Background(), "10000001", qobuz.FormatHiRes)
	if err != nil {
		t.Fatalf("FileURL: %v", err)
	}
	if file.Format != qobuz.FormatFLAC96 {
		t.Errorf("format = %s, want %s", file.Format, qobuz.FormatFLAC96)
	}
	if got := formats(); !slices.Equal(got, []int{27, 7}) {
		t.Errorf("formats requested = %v, want [27 7]", got)
	}
}

// Qobuz answers a request it cannot meet with a lower quality and no error, so not asking for
// less is only half of refusing it.
func TestALowerQualityThanAskedForIsAcceptedOnlyWithFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noFallback bool
	}{
		{"fallback", false},
		{"no fallback", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var server *httptest.Server
			server, formats := fileURLServer(t, func(_ int, w http.ResponseWriter, query url.Values) bool {
				if !qobuztest.SignedWith(query, "good") {
					return refuse(w, http.StatusBadRequest)
				}
				qobuztest.WriteJSON(w, http.StatusOK, map[string]any{
					"url": server.URL + "/stream", "format_id": int(qobuz.FormatFLAC),
				})
				return true
			})
			client := qobuz.New(qobuz.Options{
				APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"good", "bad"},
				NoFallback: tc.noFallback, RetryWait: time.Millisecond,
			})

			path := filepath.Join(t.TempDir(), "01 - First Song.flac")
			file, err := client.Fetch(context.Background(), "10000001", qobuz.FormatHiRes, path, nil)
			switch {
			case !tc.noFallback:
				if err != nil || file.Format != qobuz.FormatFLAC {
					t.Errorf("Fetch = %+v, %v, want the flac-16 on offer", file, err)
				}
			case err == nil:
				t.Errorf("Fetch accepted %s for %s", file.Format, qobuz.FormatHiRes)
			case !strings.Contains(err.Error(), "flac-16") || !strings.Contains(err.Error(), "flac-24-192"):
				t.Errorf("Fetch error = %v, want it to name both qualities", err)
			}
			if got := formats(); !slices.Equal(got, []int{27}) {
				t.Errorf("formats requested = %v, want [27]", got)
			}
		})
	}
}

// A caller that leaves while a secret is being refused gets its own reason back, not the
// refusal, and no further combination is tried.
func TestFileURLStopsWithItsCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := 0
	real := http.DefaultTransport
	http.DefaultTransport = roundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		cancel()
		return &http.Response{
			StatusCode: http.StatusBadRequest, Request: r, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{"message":"Invalid Request Signature"}`)),
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = real })
	client := qobuz.New(qobuz.Options{
		APIURL: "http://qobuz.invalid", AuthToken: "token", AppID: "798273057", Secrets: []string{"a", "b"},
	})

	_, err := client.FileURL(ctx, "10000001", qobuz.FormatHiRes)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("FileURL error = %v, want context.Canceled", err)
	}
	if requests != 1 {
		t.Errorf("getFileUrl was requested %d times, want 1", requests)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An album is not fetched again for the cover it lacks, so a passing failure must not lose it.
func TestSaveImageRepeatsAPassingFailure(t *testing.T) {
	const larger, published = "/1_max.jpg", "/1_600.jpg"
	for _, tc := range []struct {
		name     string
		failures map[string][]int // answered in turn, then the path is served
		want     []string
	}{
		{"on the size asked for", map[string][]int{larger: {503, 503}}, []string{larger, larger, larger}},
		{"on the published one", map[string][]int{larger: {404}, published: {429}}, []string{larger, published, published}},
		{"but not a refusal", map[string][]int{larger: {403}}, []string{larger, published}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requested = append(requested, r.URL.Path)
				if left := tc.failures[r.URL.Path]; len(left) > 0 {
					tc.failures[r.URL.Path] = left[1:]
					w.WriteHeader(left[0])
					return
				}
				_, _ = w.Write([]byte(r.URL.Path))
			}))
			t.Cleanup(server.Close)
			client := qobuz.New(qobuz.Options{RetryWait: time.Millisecond})

			path := filepath.Join(t.TempDir(), "cover.jpg")
			if err := client.SaveImage(context.Background(), server.URL+published, qobuz.CoverMax, path); err != nil {
				t.Errorf("SaveImage: %v", err)
			}
			if !slices.Equal(requested, tc.want) {
				t.Errorf("requested %v, want %v", requested, tc.want)
			}
		})
	}
}

// With the service down every album of a discography would wait through its own attempts. Once
// one operation has spent them the next ones ask once, until something works again; the image
// host is judged apart. A single attempt is not enough to settle for a lower quality.
func TestALastingFailureIsWaitedOutOnce(t *testing.T) {
	const larger, published = "/1_max.jpg", "/1_600.jpg"
	var requested []string
	var failing map[string]bool
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path
		if name == "/track/getFileUrl" {
			name = r.URL.Query().Get("format_id")
		}
		requested = append(requested, name)
		if failing[name] {
			refuse(w, http.StatusServiceUnavailable)
			return
		}
		qobuztest.WriteJSON(w, http.StatusOK, map[string]any{
			"id": "1", "tracks": map[string]any{"items": []any{map[string]any{"id": "1"}}},
			"url": server.URL + "/stream", "format_id": qobuztest.MustAtoi("0" + r.URL.Query().Get("format_id")),
		})
	}))
	t.Cleanup(server.Close)
	client := qobuz.New(qobuz.Options{
		APIURL: server.URL, AuthToken: "token", AppID: "798273057", Secrets: []string{"s"},
		RetryWait: time.Millisecond,
	})
	path := filepath.Join(t.TempDir(), "file")

	album := func() error { _, err := client.Album(context.Background(), "1"); return err }
	track := func() error {
		_, err := client.Fetch(context.Background(), "1", qobuz.FormatHiRes, path, nil)
		return err
	}
	cover := func() error {
		return client.SaveImage(context.Background(), server.URL+published, qobuz.CoverMax, path)
	}

	for i, step := range []struct {
		name    string
		call    func() error
		failing []string
		want    []string
		wantErr bool
	}{
		{"cover, images down", cover, []string{larger, published}, []string{larger, larger, larger, published}, true},
		{"cover, images still down", cover, []string{larger, published}, []string{larger, published}, true},
		{"album, service down", album, []string{"/album/get"}, slices.Repeat([]string{"/album/get"}, 3), true},
		{"album, service still down", album, []string{"/album/get"}, []string{"/album/get"}, true},
		{"track, service still down", track, []string{"27"}, []string{"27"}, true},
		{"cover, images back", cover, nil, []string{larger}, false},
		{"cover, a passing failure", cover, []string{larger}, []string{larger, larger, larger, published}, false},
		{"album, not helped by the images", album, []string{"/album/get"}, []string{"/album/get"}, true},
		{"album, service back", album, nil, []string{"/album/get"}, false},
		{"track, one quality failing", track, []string{"27"}, []string{"27", "27", "27", "7", "/stream"}, false},
		{"track, the same for the next", track, []string{"27"}, []string{"27", "27", "27", "7", "/stream"}, false},
		{"track, every quality failing", track, []string{"27", "7", "6"}, []string{"27", "27", "27", "7", "7", "7", "6", "6", "6"}, true},
		{"track, still failing", track, []string{"27", "7", "6"}, []string{"27"}, true},
	} {
		requested, failing = nil, map[string]bool{}
		for _, name := range step.failing {
			failing[name] = true
		}
		if err := step.call(); (err != nil) != step.wantErr {
			t.Errorf("%d %s: error = %v, want one: %v", i, step.name, err, step.wantErr)
		}
		if !slices.Equal(requested, step.want) {
			t.Errorf("%d %s: requested %v, want %v", i, step.name, requested, step.want)
		}
	}
}
