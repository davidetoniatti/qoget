package download_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/davidetoniatti/qoget/internal/download"
	"github.com/davidetoniatti/qoget/internal/qobuz"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

// downloadSlowly downloads one track titled title to out. Its first attempt breaks off at 1.5 MiB
// of 2, slowly enough to be redrawn, and the second is of a few KiB: the count goes back.
func downloadSlowly(t *testing.T, title string, out io.Writer, interactive bool) {
	t.Helper()
	const redraw = 120 * time.Millisecond
	var attempts atomic.Int32
	stream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(redraw)
		if attempts.Add(1) > 1 {
			// With its length the last state shows a percentage, and is longer than the final line.
			file := qobuztest.FixtureBytes("blank.flac")
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			_, _ = w.Write(file)
			return
		}
		w.Header().Set("Content-Length", "2097152")
		for range 3 {
			_, _ = w.Write(make([]byte, 512<<10))
			w.(http.Flusher).Flush()
			time.Sleep(redraw)
		}
	}))
	t.Cleanup(stream.Close)

	album := firstAlbum()
	album.Tracks = album.Tracks[:1]
	album.Tracks[0].Title = title
	stub := qobuztest.New(album)
	stub.File = func(url.Values) (int, map[string]any) {
		return 200, map[string]any{"url": stream.URL, "format_id": 7}
	}
	h := start(t, stub, qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.Out = out; o.Interactive = interactive; o.NoCover = true })
	if _, err := d.AlbumByID(context.Background(), album.ID); err != nil {
		t.Fatal(err)
	}
}

// cells is how many columns s takes; East Asian characters take two.
func cells(s string) int {
	wide := strings.Count(s, "交") + strings.Count(s, "響")
	return utf8.RuneCountInString(s) + wide
}

// checkRedrawn reads what a terminal was sent for a track titled title: every state of its line
// has to fit in the columns, or it wraps and is no longer redrawn in place, and to cover the
// one before it.
func checkRedrawn(t *testing.T, output, title string, columns int) {
	t.Helper()
	if strings.Contains(output, "\x1b") {
		t.Errorf("output holds escape codes, which not every Windows console reads: %q", output)
	}
	_, line, _ := strings.Cut(strings.TrimSuffix(output, "\n"), "\n")
	states := strings.Split(line, "\r")
	if len(states) < 5 {
		t.Fatalf("the line was not redrawn: %q", line)
	}
	for i, state := range states[1:] {
		if before := strings.TrimRight(states[i], " "); cells(state) < cells(before) {
			t.Errorf("%q leaves the end of %q on screen", state, before)
		}
		if i < len(states)-2 && cells(state) >= columns {
			t.Errorf("%q does not fit in %d columns", state, columns)
		}
	}
	if final := states[len(states)-1]; final != "  [1/1] 01. "+title+".flac  flac-24-96" {
		t.Errorf("final line = %q", final)
	}
	if !strings.Contains(line, "%  1.0 MiB") {
		t.Errorf("no progress shown: %q", line)
	}
}

func TestTheProgressLineIsRedrawnInPlace(t *testing.T) {
	for name, title := range map[string]string{
		"short": "Opening Track",
		"long":  "Symphony No. 9 in D Minor, Op. 125 Choral- IV. Finale. Presto - Allegro assai",
		"wide":  strings.Repeat("交響", 18),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			downloadSlowly(t, title, &out, true)
			checkRedrawn(t, out.String(), title, 80)
		})
	}
}

func TestProgressElsewhereThanOnATerminalIsPlainLines(t *testing.T) {
	var out strings.Builder
	downloadSlowly(t, "Opening Track", &out, false)
	if strings.ContainsAny(out.String(), "\r\x1b") || strings.Count(out.String(), "\n") != 3 {
		t.Errorf("output = %q, want the album and the track's start and end, a line each", out.String())
	}
}
