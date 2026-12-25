package download_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/davidetoniatti/qoget/internal/download"
	"github.com/davidetoniatti/qoget/internal/history"
	"github.com/davidetoniatti/qoget/internal/qobuz"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

func firstAlbum() qobuztest.Album {
	return qobuztest.Album{
		ID: "abc123def456g", Title: "First Album", Artist: "Some Band", Label: "Some Label", Genre: "Metal",
		Date: "2023-03-03", UPC: "0000000000002", ReleaseType: "album",
		Tracks: []qobuztest.Track{
			{ID: 900000001, Title: "Opening Track", Seconds: 300, Position: 1, Medium: 1, Composer: "A Composer"},
			{ID: 900000002, Title: "Second Track", Seconds: 400, Position: 2, Medium: 1},
		},
	}
}

func boxSet() qobuztest.Album {
	return qobuztest.Album{
		ID: "box", Title: "Live Set", Version: "Deluxe Edition", Artist: "Slash/Band", Label: "Other Label", Date: "1992-10-27",
		Tracks: []qobuztest.Track{
			{ID: 1, Title: "Track One", Seconds: 300, Position: 1, Medium: 1},
			{ID: 2, Title: "Track Two", Seconds: 300, Position: 2, Medium: 1},
			{ID: 3, Title: "Track Three", Seconds: 300, Position: 1, Medium: 2},
		},
	}
}

type harness struct {
	stub   *qobuztest.Stub
	client *qobuz.Client
	dir    string
	out    bytes.Buffer
}

func start(t *testing.T, stub *qobuztest.Stub, opts qobuz.Options) *harness {
	t.Helper()
	opts.AuthToken, opts.RetryWait = "token", time.Millisecond
	return &harness{stub: stub, client: stub.Start(t, opts), dir: t.TempDir()}
}

func (h *harness) downloader(t *testing.T, mutate func(*download.Options)) *download.Downloader {
	t.Helper()
	opts := download.Options{Client: h.client, Directory: h.dir, Quality: qobuz.FormatHiRes, Out: &h.out}
	if mutate != nil {
		mutate(&opts)
	}
	d, err := download.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func comments(t *testing.T, path string) map[string]string {
	t.Helper()
	_, fields, _ := qobuztest.ReadFLAC(t, path)
	return fields
}

// picture is the one a file embeds, nil for none.
func picture(t *testing.T, path string) []byte {
	t.Helper()
	_, _, pictures := qobuztest.ReadFLAC(t, path)
	if len(pictures) == 0 {
		return nil
	}
	return pictures[0].ImageData
}

func hasPicture(t *testing.T, path string) bool {
	t.Helper()
	return picture(t, path) != nil
}

// The whole point: an album URL becomes a folder of tagged files with a cover.
func TestAlbumBecomesATaggedFolder(t *testing.T) {
	h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.EmbedArt = true })

	result, err := d.AlbumByID(context.Background(), "abc123def456g")
	if err != nil {
		t.Fatalf("AlbumByID: %v", err)
	}
	want := filepath.Join(h.dir, "Some Band - First Album (2023) [24B-96kHz]")
	if result.Dir != want || result.Downloaded != 2 || result.Failed != 0 {
		t.Fatalf("result = %+v, want dir %s and 2 downloaded", result, want)
	}

	first := filepath.Join(want, "01. Opening Track.flac")
	for _, name := range []string{first, filepath.Join(want, "02. Second Track.flac"), filepath.Join(want, "cover.jpg")} {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("%s did not arrive: %v", name, err)
		}
	}
	cover, _ := os.ReadFile(filepath.Join(want, "cover.jpg"))
	if len(cover) != len(qobuztest.LargeCoverBytes()) {
		t.Errorf("cover is %d bytes, want the large rendition (%d)", len(cover), len(qobuztest.LargeCoverBytes()))
	}

	fields := comments(t, first)
	for k, v := range map[string]string{
		"TITLE": "Opening Track", "ARTIST": "Some Band", "ALBUM": "First Album", "ALBUMARTIST": "Some Band", "COMPOSER": "A Composer",
		"GENRE": "Metal", "DATE": "2023-03-03", "LABEL": "Some Label", "BARCODE": "0000000000002",
		"TRACKNUMBER": "1", "TRACKTOTAL": "2", "DISCNUMBER": "1", "DISCTOTAL": "1", "ISRC": "GBBKS1700001",
	} {
		if fields[k] != v {
			t.Errorf("%s = %q, want %q", k, fields[k], v)
		}
	}
	if !hasPicture(t, first) {
		t.Error("the cover should be embedded")
	}
	if got := h.stub.Count("/image/abc123def456g_max.jpg"); got != 1 {
		t.Errorf("the cover was fetched %d times, want 1 for the folder and the tracks", got)
	}
	if entries, _ := os.ReadDir(want); len(entries) != 3 {
		t.Errorf("folder holds %d entries, want 3 (no .part, no .m3u)", len(entries))
	}
}

// A second run does nothing: the history says the album is done, and the files that are
// already on disk are not fetched again when the history is off.
func TestAlbumIsNotDownloadedTwice(t *testing.T) {
	h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
	store, err := history.Open(filepath.Join(t.TempDir(), "downloaded.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d := h.downloader(t, func(o *download.Options) { o.History = store })

	if _, err := d.AlbumByID(context.Background(), "abc123def456g"); err != nil {
		t.Fatal(err)
	}
	if !store.Has("album", "abc123def456g") {
		t.Fatal("a complete album goes into the history")
	}
	result, err := d.AlbumByID(context.Background(), "abc123def456g")
	if err != nil || result.Skipped != 2 || result.Downloaded != 0 {
		t.Errorf("second run = %+v, %v; want everything skipped", result, err)
	}

	plain := h.downloader(t, nil)
	result, err = plain.AlbumByID(context.Background(), "abc123def456g")
	if err != nil || result.Skipped != 2 {
		t.Errorf("run without history = %+v, %v; want files on disk skipped", result, err)
	}
	if got := h.stub.Count("/stream/900000001.flac"); got != 1 {
		t.Errorf("the stream was fetched %d times, want 1", got)
	}
}

func TestMultiDiscAlbumGetsDiscFolders(t *testing.T) {
	h := start(t, qobuztest.New(boxSet()), qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.AlbumM3U = true; o.NoCover = true })

	result, err := d.AlbumByID(context.Background(), "box")
	if err != nil {
		t.Fatal(err)
	}
	// The slash in the artist's name is not a path separator, and the version joins the title.
	want := filepath.Join(h.dir, "Slash-Band - Live Set (Deluxe Edition) (1992) [24B-96kHz]")
	if result.Dir != want {
		t.Fatalf("dir = %s, want %s", result.Dir, want)
	}
	for _, name := range []string{"Disc 1/01. Track One.flac", "Disc 1/02. Track Two.flac", "Disc 2/01. Track Three.flac"} {
		if _, err := os.Stat(filepath.Join(want, name)); err != nil {
			t.Errorf("%s did not arrive: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(want, "cover.jpg")); !os.IsNotExist(err) {
		t.Error("NoCover should leave no cover.jpg")
	}
	fields := comments(t, filepath.Join(want, "Disc 2/01. Track Three.flac"))
	if fields["DISCNUMBER"] != "2" || fields["DISCTOTAL"] != "2" || fields["TRACKTOTAL"] != "1" {
		t.Errorf("disc 2 tags = %v", fields)
	}
	m3u, err := os.ReadFile(filepath.Join(want, filepath.Base(want)+".m3u"))
	if err != nil {
		t.Fatalf("m3u: %v", err)
	}
	if !strings.Contains(string(m3u), "Disc 1/01. Track One.flac\n") || !strings.HasPrefix(string(m3u), "#EXTM3U\n") {
		t.Errorf("m3u = %q", m3u)
	}
}

// The folder says what the files carry, not what was asked for: a 16-bit master asked for
// in hi-res is a 16-bit folder, and MP3 has no bit depth to speak of.
func TestFolderNamesTheDeliveredQuality(t *testing.T) {
	cd := firstAlbum()
	cd.MaxBitDepth, cd.MaxSampleRate, cd.NoHiRes = 16, 44.1, true
	h := start(t, qobuztest.New(cd), qobuz.Options{})

	if _, err := h.downloader(t, nil).AlbumByID(context.Background(), cd.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "Some Band - First Album (2023) [16B-44.1kHz]")); err != nil {
		t.Error("a 16-bit master should be named as one")
	}

	mp3 := h.downloader(t, func(o *download.Options) { o.Quality = qobuz.FormatMP3 })
	if _, err := mp3.AlbumByID(context.Background(), cd.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "Some Band - First Album (2023) [MP3-320]", "01. Opening Track.mp3")); err != nil {
		t.Error("an MP3 download should be named as one and carry .mp3")
	}
}

func TestOneFailingTrackDoesNotAbandonTheAlbum(t *testing.T) {
	stub := qobuztest.New(firstAlbum())
	stub.File = func(query url.Values) (int, map[string]any) {
		if query.Get("track_id") == "900000001" {
			return 200, map[string]any{"format_id": 27} // no url: the account may not stream it
		}
		return 200, map[string]any{
			"url": stub.BaseURL + "/stream/" + query.Get("track_id") + ".flac", "format_id": 27,
			"bit_depth": 24, "sampling_rate": 96,
		}
	}
	h := start(t, stub, qobuz.Options{})
	store, _ := history.Open(filepath.Join(t.TempDir(), "h.txt"))
	d := h.downloader(t, func(o *download.Options) { o.History = store; o.AlbumM3U = true })

	result, err := d.AlbumByID(context.Background(), "abc123def456g")
	if !errors.Is(err, qobuz.ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable for the missing track", err)
	}
	if result.Downloaded != 1 || result.Failed != 1 {
		t.Errorf("result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(result.Dir, "02. Second Track.flac")); err != nil {
		t.Error("the other track should still have arrived")
	}
	m3u, err := os.ReadFile(filepath.Join(result.Dir, filepath.Base(result.Dir)+".m3u"))
	if err != nil || string(m3u) != "#EXTM3U\n02. Second Track.flac\n" {
		t.Errorf("m3u = %q, %v; want only the track that arrived", m3u, err)
	}
	if store.Has("album", "abc123def456g") {
		t.Error("an incomplete album must not go into the history, so a later run finishes it")
	}
	if !strings.Contains(h.out.String(), "failed") {
		t.Errorf("output should say what failed:\n%s", h.out.String())
	}
}

// Failures are read in one list at the end of the run, where a track's title says little.
func TestEveryTrackFailureNamesItsAlbum(t *testing.T) {
	ctx := context.Background()
	const id = "abc123def456g"
	for name, fetch := range map[string]func(*harness, *download.Downloader) error{
		"album": func(h *harness, d *download.Downloader) error {
			album, err := h.client.Album(ctx, id)
			if err != nil {
				return err
			}
			album.Tracks[0].Streamable = false
			_, err = d.Album(ctx, album)
			return err
		},
		"playlist": func(h *harness, d *download.Downloader) error {
			playlist, err := h.client.Playlist(ctx, "77")
			if err != nil {
				return err
			}
			playlist.Tracks[0].Streamable = false
			playlist.Tracks[1].Album.HiResStreamable = false // refused: less than asked for
			_, err = d.Playlist(ctx, playlist)
			return err
		},
		"track": func(_ *harness, d *download.Downloader) error {
			_, err := d.TrackByID(ctx, "900000001")
			return err
		},
		"refused track": func(h *harness, _ *download.Downloader) error {
			d := h.downloader(t, func(o *download.Options) { o.NoFallback = true; o.Quality = qobuz.FormatHiRes })
			_, err := d.TrackByID(ctx, "900000001")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub := qobuztest.New(firstAlbum())
			stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix",
				Tracks: [][2]string{{id, "900000001"}, {id, "900000002"}, {id, "900000001"}}}
			stub.File = func(url.Values) (int, map[string]any) { return 200, map[string]any{"format_id": 7} }
			h := start(t, stub, qobuz.Options{})

			err := fetch(h, h.downloader(t, func(o *download.Options) { o.NoFallback = true; o.Quality = qobuz.FormatFLAC96 }))
			if err == nil {
				t.Fatal("nothing failed")
			}
			for line := range strings.Lines(err.Error()) {
				if !strings.Contains(line, "First Album") || !strings.Contains(line, "Track") {
					t.Errorf("%q does not name both the track and its album", line)
				}
			}
		})
	}
}

// A file that could not be tagged is not a finished track: left on disk, the next run would
// take it for one and record the album as complete.
func TestATrackThatCannotBeTaggedIsNotKept(t *testing.T) {
	stub := qobuztest.New(firstAlbum())
	var broken atomic.Bool
	broken.Store(true)
	stub.File = func(query url.Values) (int, map[string]any) {
		stream := stub.BaseURL + "/stream/" + query.Get("track_id") + ".flac"
		if broken.Load() && query.Get("track_id") == "900000001" {
			stream = stub.BaseURL + "/image/not-a-flac_600.jpg"
		}
		return 200, map[string]any{"url": stream, "format_id": 7, "bit_depth": 24, "sampling_rate": 96}
	}
	h := start(t, stub, qobuz.Options{})
	store, err := history.Open(filepath.Join(t.TempDir(), "h.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d := h.downloader(t, func(o *download.Options) { o.History = store })

	result, err := d.AlbumByID(context.Background(), "abc123def456g")
	if err == nil {
		t.Fatal("a track that cannot be tagged should be reported")
	}
	if result.Downloaded != 1 || result.Failed != 1 {
		t.Errorf("first run = %+v, want 1 downloaded and 1 failed", result)
	}
	path := filepath.Join(result.Dir, "01. Opening Track.flac")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the untagged file is still on disk (stat: %v)", err)
	}

	broken.Store(false)
	result, err = d.AlbumByID(context.Background(), "abc123def456g")
	if err != nil || result.Downloaded != 1 || result.Skipped != 1 {
		t.Fatalf("second run = %+v, %v; want the failed track downloaded", result, err)
	}
	if title := comments(t, path)["TITLE"]; title != "Opening Track" {
		t.Errorf("TITLE = %q after the second run", title)
	}
	if !store.Has("album", "abc123def456g") {
		t.Error("the album is complete after the second run")
	}
}

func TestATrackIsFetchedAgainAfterAServerError(t *testing.T) {
	stub := qobuztest.New(firstAlbum())
	stub.StreamFailures = 2
	h := start(t, stub, qobuz.Options{Attempts: 3})

	if _, err := h.downloader(t, nil).AlbumByID(context.Background(), "abc123def456g"); err != nil {
		t.Fatalf("AlbumByID: %v", err)
	}
	if got := stub.Count("/stream/900000001.flac"); got != 3 {
		t.Errorf("the first stream was asked for %d times, want 3", got)
	}
}

// The folder is named before anything transfers, so a track that arrives in less than the
// folder says has to say so itself.
func TestALoweredQualityIsShown(t *testing.T) {
	album := firstAlbum()
	album.MaxSampleRate = 192
	stub := qobuztest.New(album)
	stub.File = func(query url.Values) (int, map[string]any) {
		if query.Get("format_id") == "27" {
			return 500, map[string]any{"message": "internal error"}
		}
		return 200, map[string]any{
			"url": stub.BaseURL + "/stream/" + query.Get("track_id") + ".flac", "format_id": 7,
			"bit_depth": 24, "sampling_rate": 96,
		}
	}
	h := start(t, stub, qobuz.Options{})

	result, err := h.downloader(t, nil).AlbumByID(context.Background(), album.ID)
	if err != nil || result.Downloaded != 2 {
		t.Fatalf("result = %+v, %v; want both tracks one quality lower", result, err)
	}
	if !strings.Contains(h.out.String(), "01. Opening Track.flac  flac-24-96 24-bit/96kHz\n") {
		t.Errorf("output should name the quality delivered:\n%s", h.out.String())
	}
}

// Whether or not one is wanted there, a cover.jpg already in the folder is somebody's, so it is
// neither replaced nor removed, nor embedded in place of the album's own.
func TestAnExistingCoverIsLeftAlone(t *testing.T) {
	const image = "/image/abc123def456g_max.jpg"
	for _, tc := range []struct {
		name     string
		noCover  bool
		embed    bool
		requests int
		fetch    func(*download.Downloader) (download.Result, error)
	}{
		{"no cover, album", true, false, 0, func(d *download.Downloader) (download.Result, error) {
			return d.AlbumByID(context.Background(), "abc123def456g")
		}},
		{"no cover, album, embedded", true, true, 1, func(d *download.Downloader) (download.Result, error) {
			return d.AlbumByID(context.Background(), "abc123def456g")
		}},
		{"no cover, track", true, false, 0, func(d *download.Downloader) (download.Result, error) {
			return d.TrackByID(context.Background(), "900000001")
		}},
		{"no cover, track, embedded", true, true, 1, func(d *download.Downloader) (download.Result, error) {
			return d.TrackByID(context.Background(), "900000001")
		}},
		{"album, embedded", false, true, 1, func(d *download.Downloader) (download.Result, error) {
			return d.AlbumByID(context.Background(), "abc123def456g")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
			dir := filepath.Join(h.dir, "Some Band - First Album (2023) [24B-96kHz]")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			own := filepath.Join(dir, "cover.jpg")
			if err := os.WriteFile(own, []byte("my own scan"), 0o644); err != nil {
				t.Fatal(err)
			}
			d := h.downloader(t, func(o *download.Options) { o.NoCover = tc.noCover; o.EmbedArt = tc.embed })

			if _, err := tc.fetch(d); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(own); err != nil || string(data) != "my own scan" {
				t.Errorf("cover.jpg = %q, %v; want it untouched", data, err)
			}
			if got := h.stub.Count(image); got != tc.requests {
				t.Errorf("the cover was fetched %d times, want %d", got, tc.requests)
			}
			if got := hasPicture(t, filepath.Join(dir, "01. Opening Track.flac")); got != tc.embed {
				t.Errorf("embedded cover = %v, want %v", got, tc.embed)
			}
			entries, _ := os.ReadDir(dir) // the brackets in its name mean something to Glob
			for _, entry := range entries {
				if name := entry.Name(); name != "cover.jpg" && strings.Contains(name, "cover") {
					t.Errorf("temporary cover left behind: %s", name)
				}
			}
		})
	}
}

// Albums that share a folder share its cover.jpg, which is the first one's, and nothing else.
func TestAlbumsInOneFolderEmbedTheirOwnCovers(t *testing.T) {
	second := firstAlbum()
	second.ID, second.Title, second.UPC = "second", "Second Album", "0000000000003"
	second.Tracks = []qobuztest.Track{
		{ID: 900000011, Title: "Other Opening", Position: 1, Medium: 1},
		{ID: 900000012, Title: "Other Ending", Position: 2, Medium: 1},
	}
	stub := qobuztest.New(firstAlbum(), second)
	h := start(t, stub, qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.EmbedArt = true; o.FolderFormat = "{artist}" })
	dir := filepath.Join(h.dir, "Some Band")

	// One track at a time, to tell a cover this run saved for the album from another's.
	for _, id := range []string{"900000001", "900000002"} {
		if _, err := d.TrackByID(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	album, err := h.client.Album(context.Background(), "second")
	if err != nil {
		t.Fatal(err)
	}
	album.Image = stub.BaseURL + "/image/second.jpg" // served smaller than the first's
	if _, err := d.Album(context.Background(), album); err != nil {
		t.Fatal(err)
	}

	first, other := qobuztest.LargeCoverBytes(), qobuztest.FixtureBytes("cover.jpg")
	for name, want := range map[string][]byte{
		"01. Opening Track.flac": first, "02. Second Track.flac": first,
		"01. Other Opening.flac": other, "02. Other Ending.flac": other,
	} {
		if got := picture(t, filepath.Join(dir, name)); !bytes.Equal(got, want) {
			t.Errorf("%s embeds a cover of %d bytes, want its album's %d", name, len(got), len(want))
		}
	}
	if cover, err := os.ReadFile(filepath.Join(dir, "cover.jpg")); err != nil || !bytes.Equal(cover, first) {
		t.Errorf("cover.jpg is %d bytes, %v; want the first album's", len(cover), err)
	}
	for _, image := range []string{"/image/abc123def456g_max.jpg", "/image/second.jpg"} {
		if got := stub.Count(image); got != 1 {
			t.Errorf("%s was fetched %d times, want 1", image, got)
		}
	}
}

func TestAPlaylistSaysWhenACoverIsMissing(t *testing.T) {
	stub := qobuztest.New(firstAlbum())
	stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix",
		Tracks: [][2]string{{"abc123def456g", "900000001"}, {"abc123def456g", "900000002"}}}
	h := start(t, stub, qobuz.Options{})
	playlist, err := h.client.Playlist(context.Background(), "77")
	if err != nil {
		t.Fatal(err)
	}
	for i := range playlist.Tracks {
		playlist.Tracks[i].Album.Image = stub.BaseURL + "/no-such-image.jpg"
	}
	d := h.downloader(t, func(o *download.Options) { o.EmbedArt = true })

	result, err := d.Playlist(context.Background(), playlist)
	if err != nil || result.Downloaded != 2 {
		t.Fatalf("Playlist = %+v, %v; artwork is not worth failing for", result, err)
	}
	if strings.Count(h.out.String(), "cover: ") != 1 || stub.Count("/no-such-image.jpg") != 1 {
		t.Errorf("one album's missing cover should be asked for and reported once:\n%s", h.out.String())
	}
}

// The covers wait outside the library, where a run that is killed would leave them for good.
func TestAPlaylistFetchesEachCoverOnceAndOnlyWhenNeeded(t *testing.T) {
	waiting := t.TempDir()
	t.Setenv("TMPDIR", waiting)
	t.Setenv("TMP", waiting) // the one Windows reads
	stub := qobuztest.New(firstAlbum(), boxSet())
	stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix",
		Tracks: [][2]string{{"abc123def456g", "900000001"}, {"box", "1"}, {"abc123def456g", "900000002"}}}
	h := start(t, stub, qobuz.Options{})
	dir := filepath.Join(h.dir, "Mix")
	stub.File = func(query url.Values) (int, map[string]any) {
		if covers, _ := filepath.Glob(filepath.Join(dir, "*cover*")); len(covers) != 0 {
			t.Errorf("covers in the playlist's folder during the run: %v", covers)
		}
		return 200, map[string]any{"url": stub.BaseURL + "/stream/" + query.Get("track_id") + ".flac", "format_id": 27}
	}

	for _, want := range []download.Result{{Dir: dir, Downloaded: 3}, {Dir: dir, Skipped: 3}} {
		d := h.downloader(t, func(o *download.Options) { o.EmbedArt = true })
		if result, err := d.PlaylistByID(context.Background(), "77"); err != nil || result != want {
			t.Errorf("result = %+v, %v; want %+v", result, err, want)
		}
		for _, id := range []string{"abc123def456g", "box"} {
			if got := stub.Count("/image/" + id + "_max.jpg"); got != 1 {
				t.Errorf("the cover of %s was fetched %d times, want 1 for both runs", id, got)
			}
		}
		if left, _ := os.ReadDir(waiting); len(left) != 0 {
			t.Errorf("temporary covers left behind: %v", left)
		}
	}
	for _, name := range []string{"01. Opening Track.flac", "02. Track One.flac", "03. Second Track.flac"} {
		if !hasPicture(t, filepath.Join(dir, name)) {
			t.Errorf("%s carries no cover", name)
		}
	}
}

func TestSingleTrackGoesIntoItsAlbumFolder(t *testing.T) {
	h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
	d := h.downloader(t, nil)

	result, err := d.TrackByID(context.Background(), "900000002")
	if err != nil {
		t.Fatalf("TrackByID: %v", err)
	}
	path := filepath.Join(h.dir, "Some Band - First Album (2023) [24B-96kHz]", "02. Second Track.flac")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s did not arrive: %v", path, err)
	}
	if result.Downloaded != 1 {
		t.Errorf("result = %+v", result)
	}
	if fields := comments(t, path); fields["TRACKNUMBER"] != "2" || fields["TRACKTOTAL"] != "2" {
		t.Errorf("tags = %v", fields)
	}
}

func TestPlaylistIsOneFlatFolderWithAnM3U(t *testing.T) {
	stub := qobuztest.New(firstAlbum(), boxSet())
	stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix: Essentials", Owner: "Qobuz",
		Tracks: [][2]string{{"box", "3"}, {"abc123def456g", "900000001"}}}
	h := start(t, stub, qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.EmbedArt = true })

	result, err := d.PlaylistByID(context.Background(), "77")
	if err != nil {
		t.Fatalf("PlaylistByID: %v", err)
	}
	dir := filepath.Join(h.dir, "Mix- Essentials")
	if result.Dir != dir || result.Downloaded != 2 {
		t.Fatalf("result = %+v", result)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"01. Track Three.flac", "02. Opening Track.flac", "Mix- Essentials.m3u"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("folder = %v, want %v", names, want)
	}
	fields := comments(t, filepath.Join(dir, "01. Track Three.flac"))
	if fields["ALBUM"] != "Live Set (Deluxe Edition)" || fields["TRACKNUMBER"] != "1" || fields["DISCNUMBER"] != "2" {
		t.Errorf("a playlist track keeps its album's tags: %v", fields)
	}
	if !hasPicture(t, filepath.Join(dir, "02. Opening Track.flac")) {
		t.Error("EmbedArt should embed each track's own cover")
	}
}

// A track read on its own brings its album without the listing, and still has to come out as
// the album download would write it: {tracktotal} and TRACKTOTAL count the disc.
func TestATrackOfAMultiDiscAlbumMatchesTheAlbumDownload(t *testing.T) {
	stub := qobuztest.New(boxSet())
	stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix", Tracks: [][2]string{{"box", "1"}, {"box", "3"}}}
	h := start(t, stub, qobuz.Options{})
	template := func(o *download.Options) { o.TrackFormat = "{tracknumber} of {tracktotal}" }

	d := h.downloader(t, template)
	if _, err := d.PlaylistByID(context.Background(), "77"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "3"} {
		if _, err := d.TrackByID(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	if got := stub.Count("/api.json/0.2/album/get"); got != 1 {
		t.Errorf("the album was read %d times, want 1", got)
	}
	if total := comments(t, filepath.Join(h.dir, "Mix", "01 of 2.flac"))["TRACKTOTAL"]; total != "2" {
		t.Errorf("TRACKTOTAL = %q in the playlist, want the disc's 2", total)
	}

	result, err := d.AlbumByID(context.Background(), "box")
	if err != nil || result.Skipped != 2 || result.Downloaded != 1 {
		t.Errorf("album = %+v, %v; want the two tracks found on disk", result, err)
	}
	if total := comments(t, filepath.Join(result.Dir, "Disc 2", "01 of 1.flac"))["TRACKTOTAL"]; total != "1" {
		t.Errorf("TRACKTOTAL = %q for the single track, want the disc's 1", total)
	}

	// An album that cannot be read is no reason to go without the track.
	unlisted := boxSet()
	unlisted.OmitListing = true
	h = start(t, qobuztest.New(unlisted), qobuz.Options{})
	result, err = h.downloader(t, template).TrackByID(context.Background(), "3")
	if err != nil || result.Downloaded != 1 {
		t.Fatalf("without the listing: %+v, %v", result, err)
	}
	if total := comments(t, filepath.Join(result.Dir, "Disc 2", "01 of 3.flac"))["TRACKTOTAL"]; total != "3" {
		t.Errorf("TRACKTOTAL = %q without the listing, want the album's 3", total)
	}
}

func TestArtistDiscographyCanBeAlbumsOnly(t *testing.T) {
	ep := firstAlbum()
	ep.ID, ep.Title, ep.ReleaseType = "ep", "Short Release", "epmini"
	single := firstAlbum()
	single.ID, single.Title, single.ReleaseType = "single", "Second Track (Single)", ""
	various := firstAlbum()
	various.ID, various.Title, various.Artist, various.ReleaseType = "va", "A Compilation", "Various Artists", "album"
	stub := qobuztest.New(firstAlbum(), ep, single, various)
	stub.ArtistName = "Some Band"
	stub.ArtistAlbums = []string{"abc123def456g", "ep", "single", "va"}
	h := start(t, stub, qobuz.Options{})

	d := h.downloader(t, func(o *download.Options) { o.AlbumsOnly = true })
	result, err := d.ArtistByID(context.Background(), "50505")
	if err != nil {
		t.Fatalf("ArtistByID: %v", err)
	}
	if result.Downloaded != 2 {
		t.Errorf("downloaded %d tracks, want the 2 of the one real album", result.Downloaded)
	}
	entries, _ := os.ReadDir(h.dir)
	if len(entries) != 1 || entries[0].Name() != "Some Band - First Album (2023) [24B-96kHz]" {
		t.Errorf("folders = %v", entries)
	}

	everything := h.downloader(t, nil)
	if result, err := everything.ArtistByID(context.Background(), "50505"); err != nil || result.Downloaded != 6 {
		t.Errorf("without AlbumsOnly: %+v, %v; want the 3 other releases too", result, err)
	}
}

// A discography is counted in tracks, whatever kept an album from being downloaded.
func TestADiscographyCountsTheTracksOfAlbumsItDoesNotDownload(t *testing.T) {
	done, unwritable, empty := firstAlbum(), firstAlbum(), firstAlbum()
	done.ID, unwritable.ID, unwritable.Title = "done", "unwritable", "Unwritable"
	empty.ID, empty.Tracks = "empty", nil
	unreadable := firstAlbum()
	unreadable.ID, unreadable.OmitListing = "unreadable", true
	stub := qobuztest.New(done, unwritable, unreadable, empty)
	stub.ArtistAlbums = []string{"done", "unwritable", "unreadable", "empty"}
	h := start(t, stub, qobuz.Options{})
	if err := os.WriteFile(filepath.Join(h.dir, "Unwritable"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "h.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add("album", "done"); err != nil {
		t.Fatal(err)
	}
	d := h.downloader(t, func(o *download.Options) { o.History = store; o.FolderFormat = "{album}" })

	result, err := d.ArtistByID(context.Background(), "50505")
	if err == nil {
		t.Error("three albums failed without an error")
	}
	// One at least for the album that claims no tracks.
	if result.Skipped != 2 || result.Failed != 2+2+1 || result.Downloaded != 0 {
		t.Errorf("result = %+v, want 2 tracks skipped and 5 failed", result)
	}
}

func TestIsAlbum(t *testing.T) {
	for _, tc := range []struct {
		album qobuz.Album
		want  bool
	}{
		{qobuz.Album{Title: "First Album", Artist: "Some Band", ReleaseType: "album"}, true},
		{qobuz.Album{Title: "First Album", Artist: "Some Band"}, true},
		{qobuz.Album{Title: "Some Release - EP", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "Short Release", Artist: "Some Band", ReleaseType: "epmini"}, false},
		{qobuz.Album{Title: "A Single", Artist: "Some Band", ReleaseType: "single"}, false},
		{qobuz.Album{Title: "On Stage", Artist: "Some Band", ReleaseType: "live"}, true},
		{qobuz.Album{Title: "Best Of", Artist: "Some Band", ReleaseType: "compilation"}, true},
		{qobuz.Album{Title: "Best Of", Artist: "Various Artists", ReleaseType: "compilation"}, false},
		{qobuz.Album{Title: "Odds and Ends", Artist: "Some Band", ReleaseType: "other"}, true},
		{qobuz.Album{Title: "The Singles 1986-1998", Artist: "Some Band"}, true},
		{qobuz.Album{Title: "Single Life", Artist: "Some Band"}, true},
		{qobuz.Album{Title: "Some Release - Single", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "Song (Single Version)", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "Song (2020 Single)", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "Song [CD Single]", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "Greatest Hits (All the Singles)", Artist: "Some Band"}, true},
		{qobuz.Album{Title: "Best Of (Live) Single Life (Deluxe)", Artist: "Some Band"}, true},
		{qobuz.Album{Title: "Some Release", Version: "Single", Artist: "Some Band"}, false},
		{qobuz.Album{Title: "A Compilation", Artist: "Various Artists", ReleaseType: "album"}, false},
		{qobuz.Album{Title: "Split Release", Artist: "Someone Else", ReleaseType: "album"}, false},
	} {
		if got := download.IsAlbum(&tc.album, "Some Band"); got != tc.want {
			t.Errorf("IsAlbum(%q by %s, %q) = %v, want %v", tc.album.Title, tc.album.Artist, tc.album.ReleaseType, got, tc.want)
		}
	}
}

func TestCustomTemplates(t *testing.T) {
	h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) {
		o.FolderFormat = "{year} {album} [{quality}] {tracktotal} tracks"
		o.TrackFormat = "{discnumber}-{tracknumber} {trackartist} - {tracktitle}"
	})
	if _, err := d.AlbumByID(context.Background(), "abc123def456g"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "2023 First Album [flac-24-96] 2 tracks", "1-01 Some Band - Opening Track.flac")); err != nil {
		t.Error(err)
	}
}

// Two tracks that end up under one name are two tracks: the second is missing, not already
// there, and its album is not complete.
func TestDifferentTracksUnderOneNameAreACollision(t *testing.T) {
	reissue := firstAlbum()
	reissue.ID, reissue.UPC = "reissue", "0000000000003"
	reissue.Tracks = []qobuztest.Track{
		{ID: 900000011, Title: "Opening Track", Seconds: 300, Position: 1, Medium: 1},
		{ID: 900000012, Title: "Second Track", Seconds: 400, Position: 2, Medium: 1},
	}
	stub := qobuztest.New(firstAlbum(), reissue)
	stub.ArtistName = "Some Band"
	stub.ArtistAlbums = []string{"abc123def456g", "reissue"}
	h := start(t, stub, qobuz.Options{})
	store, err := history.Open(filepath.Join(t.TempDir(), "h.txt"))
	if err != nil {
		t.Fatal(err)
	}

	d := h.downloader(t, func(o *download.Options) { o.History = store })
	result, err := d.ArtistByID(context.Background(), "50505")
	if err == nil || !strings.Contains(err.Error(), "{id}") {
		t.Errorf("error = %v, want one naming a variable that tells the albums apart", err)
	}
	if result.Downloaded != 2 || result.Skipped != 0 || result.Failed != 2 {
		t.Errorf("result = %+v, want 2 downloaded and 2 failed", result)
	}
	if !store.Has("album", "abc123def456g") || store.Has("album", "reissue") {
		t.Error("only the first album is complete")
	}

	// What the error suggests has to work.
	apart := h.downloader(t, func(o *download.Options) { o.History = store; o.FolderFormat = "{album} {id}" })
	if result, err := apart.ArtistByID(context.Background(), "50505"); err != nil || result.Downloaded != 2 {
		t.Errorf("with {id} in the folder template: %+v, %v; want the reissue downloaded", result, err)
	}
}

// The next run remembers nothing of the names this one gave, so it has only the file to tell
// that the album it skips is not the one it is about to record as complete.
func TestAnotherEditionsFileIsNotTakenForThisOne(t *testing.T) {
	const reissueID = "reissue"
	reissue := firstAlbum()
	reissue.ID, reissue.UPC = reissueID, "0000000000003"
	reissue.Tracks = []qobuztest.Track{{ID: 900000011, Title: "Opening Track", Seconds: 300, Position: 1, Medium: 1}}

	for _, quality := range []qobuz.Format{qobuz.FormatHiRes, qobuz.FormatMP3} {
		t.Run(quality.String(), func(t *testing.T) {
			h := start(t, qobuztest.New(firstAlbum(), reissue), qobuz.Options{})
			store, err := history.Open(filepath.Join(t.TempDir(), "h.txt"))
			if err != nil {
				t.Fatal(err)
			}
			run := func(id string) (download.Result, error) {
				d := h.downloader(t, func(o *download.Options) { o.History = store; o.Quality = quality })
				return d.AlbumByID(context.Background(), id)
			}
			first, err := run("abc123def456g")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(first.Dir, "01. Opening Track."+quality.Extension())
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			result, err := run(reissueID)
			if err == nil || !strings.Contains(err.Error(), "{id}") || result.Failed != 1 || result.Skipped != 0 {
				t.Errorf("reissue = %+v, %v; want its track failed for the name", result, err)
			}
			if store.Has("album", reissueID) {
				t.Error("an album that was not downloaded is in the history")
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
				t.Errorf("the first album's file was changed (%v)", err)
			}
		})
	}
}

// A track that never reached the disk has no use for its name.
func TestAFailedTrackLeavesItsNameToAnother(t *testing.T) {
	reissue := firstAlbum()
	reissue.ID, reissue.UPC = "reissue", "0000000000003"
	reissue.Tracks = []qobuztest.Track{{ID: 900000011, Title: "Opening Track", Seconds: 300, Position: 1, Medium: 1}}

	for name, broken := range map[string]string{
		"not fetched": "/no-such-stream",
		"not tagged":  "/image/not-a-flac_600.jpg",
	} {
		t.Run(name, func(t *testing.T) {
			stub := qobuztest.New(firstAlbum(), reissue)
			stub.File = func(query url.Values) (int, map[string]any) {
				path := broken
				if query.Get("track_id") == "900000011" {
					path = "/stream/900000011.flac"
				}
				return 200, map[string]any{"url": stub.BaseURL + path, "format_id": 7}
			}
			h := start(t, stub, qobuz.Options{})
			d := h.downloader(t, nil)

			if result, err := d.AlbumByID(context.Background(), "abc123def456g"); err == nil || result.Failed != 2 {
				t.Fatalf("first album = %+v, %v; want both tracks failed", result, err)
			}
			result, err := d.AlbumByID(context.Background(), "reissue")
			if err != nil || result.Downloaded != 1 {
				t.Fatalf("reissue = %+v, %v; want its track downloaded", result, err)
			}
			if upc := comments(t, filepath.Join(result.Dir, "01. Opening Track.flac"))["BARCODE"]; upc != reissue.UPC {
				t.Errorf("BARCODE = %q, want the reissue's", upc)
			}
		})
	}
}

// A file that does not say what it is may have been put there on purpose.
func TestAFileWithoutIdentifiersIsLeftAlone(t *testing.T) {
	for name, content := range map[string][]byte{
		"untagged":   qobuztest.FixtureBytes("blank.flac"),
		"unreadable": []byte("my own rip"),
	} {
		t.Run(name, func(t *testing.T) {
			h := start(t, qobuztest.New(firstAlbum()), qobuz.Options{})
			dir := filepath.Join(h.dir, "Some Band - First Album (2023) [24B-96kHz]")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "01. Opening Track.flac")
			if err := os.WriteFile(path, content, 0o644); err != nil {
				t.Fatal(err)
			}

			result, err := h.downloader(t, nil).AlbumByID(context.Background(), "abc123def456g")
			if err != nil || result.Skipped != 1 || result.Downloaded != 1 {
				t.Errorf("result = %+v, %v; want the file skipped", result, err)
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(after, content) {
				t.Error("the file was changed")
			}
		})
	}
}

func TestACollisionInsideAnAlbumIsListedOnce(t *testing.T) {
	album := firstAlbum()
	album.Tracks[0].Title = "#41" // a line starting with # would be a comment
	album.Tracks[1].Title = album.Tracks[0].Title
	h := start(t, qobuztest.New(album), qobuz.Options{})
	d := h.downloader(t, func(o *download.Options) { o.TrackFormat = "{tracktitle}"; o.AlbumM3U = true })

	result, err := d.AlbumByID(context.Background(), album.ID)
	if err == nil || !strings.Contains(err.Error(), "{tracknumber}") {
		t.Errorf("error = %v, want one naming a variable that tells the tracks apart", err)
	}
	if result.Downloaded != 1 || result.Failed != 1 {
		t.Errorf("result = %+v, want 1 downloaded and 1 failed", result)
	}
	m3u, err := os.ReadFile(filepath.Join(result.Dir, filepath.Base(result.Dir)+".m3u"))
	if err != nil || string(m3u) != "#EXTM3U\n./#41.flac\n" {
		t.Errorf("m3u = %q, %v; want the one file listed once", m3u, err)
	}
}

// The .m3u lists what is on disk after the run, each file once: not a track that failed, and a
// track met again, or already there from an earlier run, like any other.
func TestAPlaylistM3UListsTheFilesOnDisk(t *testing.T) {
	stub := qobuztest.New(firstAlbum(), boxSet())
	stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix",
		Tracks: [][2]string{{"box", "3"}, {"abc123def456g", "900000002"}, {"abc123def456g", "900000001"}, {"box", "3"}}}
	stub.File = func(query url.Values) (int, map[string]any) {
		if query.Get("track_id") == "900000002" {
			return 200, map[string]any{"format_id": 27}
		}
		return 200, map[string]any{"url": stub.BaseURL + "/stream/" + query.Get("track_id") + ".flac", "format_id": 27}
	}
	h := start(t, stub, qobuz.Options{})

	for _, want := range []download.Result{{Downloaded: 2, Skipped: 1, Failed: 1}, {Skipped: 3, Failed: 1}} {
		d := h.downloader(t, func(o *download.Options) { o.TrackFormat = "{tracktitle}" })
		result, err := d.PlaylistByID(context.Background(), "77")
		want.Dir = result.Dir
		if err == nil || result != want {
			t.Errorf("result = %+v, %v; want %+v", result, err, want)
		}
		m3u, err := os.ReadFile(filepath.Join(result.Dir, "Mix.m3u"))
		if err != nil || string(m3u) != "#EXTM3U\nTrack Three.flac\nOpening Track.flac\n" {
			t.Errorf("m3u = %q, %v; want the two files on disk, once each", m3u, err)
		}
	}
}

// With NoFallback an album that offers less than was asked for is refused outright, before
// anything is written or fetched.
func TestNoFallbackRefusesALowerQuality(t *testing.T) {
	cd := firstAlbum()
	cd.MaxBitDepth, cd.MaxSampleRate, cd.NoHiRes = 16, 44.1, true
	refuse := func(o *download.Options) { o.NoFallback = true }

	for _, tc := range []struct {
		name   string
		failed int
		fetch  func(*download.Downloader) (download.Result, error)
	}{
		{"album", 2, func(d *download.Downloader) (download.Result, error) {
			return d.AlbumByID(context.Background(), cd.ID)
		}},
		{"track", 1, func(d *download.Downloader) (download.Result, error) {
			return d.TrackByID(context.Background(), "900000001")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := start(t, qobuztest.New(cd), qobuz.Options{})
			result, err := tc.fetch(h.downloader(t, refuse))
			if err == nil || !strings.Contains(err.Error(), "flac-24-192") || !strings.Contains(err.Error(), "flac-16") {
				t.Errorf("error = %v, want one naming both qualities", err)
			}
			if result.Downloaded != 0 || result.Failed != tc.failed {
				t.Errorf("result = %+v, want %d failed", result, tc.failed)
			}
			if entries, _ := os.ReadDir(h.dir); len(entries) != 0 {
				t.Errorf("a refused download left %v", entries)
			}
			if got := h.stub.Count("/image/abc123def456g_max.jpg"); got != 0 {
				t.Errorf("the cover was fetched %d times", got)
			}
		})
	}

	t.Run("playlist", func(t *testing.T) {
		hires := boxSet()
		hires.MaxSampleRate = 192
		stub := qobuztest.New(cd, hires)
		stub.Playlists["77"] = qobuztest.Playlist{ID: "77", Name: "Mix",
			Tracks: [][2]string{{cd.ID, "900000001"}, {"box", "3"}}}
		h := start(t, stub, qobuz.Options{})

		result, err := h.downloader(t, refuse).PlaylistByID(context.Background(), "77")
		if err == nil || !strings.Contains(err.Error(), "Opening Track") || !strings.Contains(err.Error(), "flac-16") {
			t.Errorf("error = %v, want one naming the refused track and its quality", err)
		}
		if result.Downloaded != 1 || result.Failed != 1 {
			t.Errorf("result = %+v, want only the lower one refused", result)
		}
	})

	t.Run("mp3", func(t *testing.T) {
		h := start(t, qobuztest.New(cd), qobuz.Options{})
		d := h.downloader(t, func(o *download.Options) { o.NoFallback = true; o.Quality = qobuz.FormatMP3 })
		if result, err := d.AlbumByID(context.Background(), cd.ID); err != nil || result.Downloaded != 2 {
			t.Errorf("result = %+v, %v; every album has an MP3", result, err)
		}
	})
}
