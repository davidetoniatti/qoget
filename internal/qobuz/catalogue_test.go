package qobuz_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/davidetoniatti/qoget/internal/qobuz"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

// failingServer answers the requests for path with statuses in turn, and everything after them,
// or for another path, the way the player and the API do. It counts the requests path gets.
func failingServer(t *testing.T, path string, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			if n := int(requests.Add(1)); n <= len(statuses) {
				refuse(w, statuses[n-1])
				return
			}
		}
		switch r.URL.Path {
		case "/login":
			_, _ = w.Write([]byte(`<script src="/resources/1/bundle.js"></script>`))
		case "/resources/1/bundle.js":
			_, _ = w.Write([]byte(qobuztest.PlayerBundle("798273057", "secret")))
		default:
			qobuztest.WriteJSON(w, http.StatusOK, map[string]any{
				"id": "1", "album": map[string]any{"id": "1"},
				"tracks": map[string]any{"total": 1, "items": []any{map[string]any{"id": "1"}}},
			})
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// One bad answer in a discography would otherwise cost the album it was about.
func TestCatalogueCallsAreRepeatedThroughAPassingFailure(t *testing.T) {
	calls := map[string]func(context.Context, *qobuz.Client) error{
		"/user/get":     func(ctx context.Context, c *qobuz.Client) error { _, err := c.User(ctx); return err },
		"/album/get":    func(ctx context.Context, c *qobuz.Client) error { _, err := c.Album(ctx, "1"); return err },
		"/track/get":    func(ctx context.Context, c *qobuz.Client) error { _, err := c.Track(ctx, "1"); return err },
		"/artist/get":   func(ctx context.Context, c *qobuz.Client) error { _, err := c.Artist(ctx, "1"); return err },
		"/label/get":    func(ctx context.Context, c *qobuz.Client) error { _, err := c.Label(ctx, "1"); return err },
		"/playlist/get": func(ctx context.Context, c *qobuz.Client) error { _, err := c.Playlist(ctx, "1"); return err },
		"/album/search": func(ctx context.Context, c *qobuz.Client) error { _, err := c.SearchAlbums(ctx, "q", 1); return err },
	}
	// The player is read by whichever call comes first.
	calls["/login"], calls["/resources/1/bundle.js"] = calls["/user/get"], calls["/user/get"]

	for path, call := range calls {
		for _, tc := range []struct {
			name     string
			statuses []int
			want     int32
			wantErr  bool
		}{
			{"passing", []int{503, 429}, 3, false},
			{"lasting", slices.Repeat([]int{503}, 9), 3, true},
			{"an answer", []int{404}, 1, true},
		} {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				server, requests := failingServer(t, path, tc.statuses...)
				client := qobuz.New(qobuz.Options{APIURL: server.URL, PlayURL: server.URL, RetryWait: time.Millisecond})

				if err := call(context.Background(), client); (err != nil) != tc.wantErr {
					t.Errorf("error = %v, want one: %v", err, tc.wantErr)
				}
				if got := requests.Load(); got != tc.want {
					t.Errorf("requested %d times, want %d", got, tc.want)
				}
			})
		}
	}
}

func TestCatalogueCallsStopWithTheirCaller(t *testing.T) {
	server, requests := failingServer(t, "/album/get", 503, 503, 503)
	client := qobuz.New(qobuz.Options{APIURL: server.URL, AppID: "798273057", RetryWait: time.Minute})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	started := time.Now()
	if _, err := client.Album(ctx, "1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Album error = %v, want context.DeadlineExceeded", err)
	}
	if took := time.Since(started); took > 30*time.Second {
		t.Errorf("Album returned after %v, want it to leave the wait at once", took)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requested %d times, want 1", got)
	}
}

// A player that cannot be read says nothing about the quality, and Fetch has its own attempts:
// neither may multiply the other's.
func TestFetchReadsThePlayerNoMoreOftenThanAnyCall(t *testing.T) {
	server, requests := failingServer(t, "/login", slices.Repeat([]int{503}, 9)...)
	client := qobuz.New(qobuz.Options{APIURL: server.URL, PlayURL: server.URL, RetryWait: time.Millisecond})

	path := filepath.Join(t.TempDir(), "01 - First Song.flac")
	if _, err := client.Fetch(context.Background(), "1", qobuz.FormatHiRes, path, nil); err == nil {
		t.Error("Fetch should have failed")
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("the player was requested %d times, want 3", got)
	}
}

// listingServer pages held items, never more than limit at a time however many are asked for,
// and claims there are total of them.
func listingServer(t *testing.T, held, total, limit int) *qobuz.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		offset := qobuztest.MustAtoi(query.Get("offset"))
		items := []any{}
		for i := offset; i < min(held, offset+min(limit, qobuztest.MustAtoi(query.Get("limit")))); i++ {
			items = append(items, map[string]any{"id": i + 1, "track_number": i + 1})
		}
		page := map[string]any{"total": total, "items": items}
		qobuztest.WriteJSON(w, http.StatusOK, map[string]any{"id": "1", "albums": page, "tracks": page})
	}))
	t.Cleanup(server.Close)
	return qobuz.New(qobuz.Options{APIURL: server.URL, AppID: "798273057"})
}

// A page may hold less than was asked for, and a listing less than it claims.
func TestListingsAreReadToTheirEnd(t *testing.T) {
	listings := map[string]func(*qobuz.Client) (int, error){
		"artist": func(c *qobuz.Client) (int, error) {
			artist, err := c.Artist(context.Background(), "1")
			if err != nil {
				return 0, err
			}
			return len(artist.Albums), nil
		},
		"label": func(c *qobuz.Client) (int, error) {
			label, err := c.Label(context.Background(), "1")
			if err != nil {
				return 0, err
			}
			return len(label.Albums), nil
		},
		"playlist": func(c *qobuz.Client) (int, error) {
			playlist, err := c.Playlist(context.Background(), "1")
			if err != nil {
				return 0, err
			}
			return len(playlist.Tracks), nil
		},
	}
	for kind, read := range listings {
		for _, tc := range []struct {
			name               string
			held, total, limit int
		}{
			{"full pages", 1200, 1200, 500},
			{"short pages", 800, 800, 100},
			{"a total that never arrives", 250, 400, 100},
		} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				got, err := read(listingServer(t, tc.held, tc.total, tc.limit))
				if err != nil || got != tc.held {
					t.Errorf("read %d items, %v, want %d", got, err, tc.held)
				}
			})
		}
	}
}

func TestAlbumReadsAListingLongerThanOnePage(t *testing.T) {
	for _, limit := range []int{500, 100} {
		album, err := listingServer(t, 1201, 1201, limit).Album(context.Background(), "1")
		if err != nil {
			t.Errorf("pages of %d: %v", limit, err)
			continue
		}
		if len(album.Tracks) != 1201 || album.Tracks[1200].ID != "1201" {
			t.Errorf("pages of %d: read %d tracks, want 1201 in order", limit, len(album.Tracks))
		}
	}
}
