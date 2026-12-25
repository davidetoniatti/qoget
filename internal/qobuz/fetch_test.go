package qobuz_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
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
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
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
