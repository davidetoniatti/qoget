// Package download turns what the catalogue describes into files on disk: an album into a
// folder of tagged tracks with its cover, a playlist into a folder with an .m3u, an artist or
// label into one folder per album.
package download

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/davidetoniatti/qoget/internal/history"
	"github.com/davidetoniatti/qoget/internal/naming"
	"github.com/davidetoniatti/qoget/internal/qobuz"
	"github.com/davidetoniatti/qoget/internal/tag"
)

// CoverName is the file an album's artwork is saved under, beside the tracks.
const CoverName = "cover.jpg"

// DefaultFolderMP3 replaces the default folder template when MP3 is asked for: the bit
// depth and sampling rate of the master say nothing about a lossy file.
const DefaultFolderMP3 = "{artist} - {album} ({year}) [MP3-320]"

// Options configures a Downloader.
type Options struct {
	Client    *qobuz.Client
	Directory string
	Quality   qobuz.Format

	// NoFallback fails what is not offered in Quality instead of taking the best there is.
	NoFallback bool

	FolderFormat string
	TrackFormat  string

	// EmbedArt puts the cover into every track's tags; NoCover saves no cover.jpg beside
	// them. CoverSize is which rendition is fetched.
	EmbedArt  bool
	NoCover   bool
	CoverSize qobuz.CoverSize

	// AlbumM3U writes a playlist file beside every album; NoPlaylistM3U leaves one out of a
	// downloaded playlist, which otherwise always gets one.
	AlbumM3U      bool
	NoPlaylistM3U bool

	// AlbumsOnly leaves singles, EPs and various-artists compilations out of an artist's
	// or a label's discography.
	AlbumsOnly bool

	// History is what has been downloaded already; nil skips nothing.
	History *history.Store

	// Out is where progress is written. Interactive redraws the current line with \r,
	// for a terminal; otherwise every line is final.
	Out         io.Writer
	Interactive bool
}

// Downloader fetches albums, tracks, playlists, artists and labels.
type Downloader struct {
	opts Options

	// given is the id of the track each file on disk was taken for or written as in this run,
	// which is what tells a track met again from another one that the templates give the same
	// name. A track that failed holds no name.
	given map[string]string

	// totals holds the trackTotals of each album read in this run, nil for one that could not be.
	totals map[string]map[int]int

	// saved is the id of the album each cover.jpg written in this run is of.
	saved map[string]string
}

// errNameTaken names {tracknumber} because it is the one variable that differs for every
// track of a disc and of a playlist, and {id} because it is the album's.
var errNameTaken = errors.New("another track was already given this name: " +
	"add {tracknumber} to the track template, or {id} to the folder template if they are on different albums")

// New checks the options and builds a Downloader.
func New(opts Options) (*Downloader, error) {
	if opts.Directory == "" {
		return nil, errors.New("download: no directory")
	}
	if opts.FolderFormat == "" {
		opts.FolderFormat = naming.DefaultFolder
	}
	if opts.TrackFormat == "" {
		opts.TrackFormat = naming.DefaultTrack
	}
	if opts.CoverSize == "" {
		opts.CoverSize = qobuz.CoverMax
	}
	return &Downloader{opts: opts, given: map[string]string{}, totals: map[string]map[int]int{}, saved: map[string]string{}}, nil
}

// Result is what one download did.
type Result struct {
	// Dir is the folder the files went into.
	Dir string
	// Downloaded, Skipped and Failed count tracks. Skipped ones were already on disk or in
	// the history.
	Downloaded, Skipped, Failed int
}

// Add counts another result's tracks into this one.
func (r *Result) Add(o Result) {
	r.Downloaded += o.Downloaded
	r.Skipped += o.Skipped
	r.Failed += o.Failed
}

// AlbumByID fetches an album's listing and downloads it.
func (d *Downloader) AlbumByID(ctx context.Context, id string) (Result, error) {
	album, err := d.opts.Client.Album(ctx, id)
	if err != nil {
		return Result{}, err
	}
	return d.Album(ctx, album)
}

// Album downloads a whole album into a folder named by the folder template.
//
// One track that cannot be fetched does not abandon the rest: an album missing a track is
// still worth having, and the failures are returned together so the reason each file is
// absent survives.
func (d *Downloader) Album(ctx context.Context, album *qobuz.Album) (Result, error) {
	if d.opts.History.Has("album", album.ID) {
		d.printf("skipping %s - %s: already downloaded (see history)\n", album.Artist, album.FullTitle())
		return Result{Skipped: len(album.Tracks)}, nil
	}
	format, err := d.format(album)
	if err != nil {
		return Result{Failed: len(album.Tracks)}, fmt.Errorf("%s: %w", album.FullTitle(), err)
	}
	dir := filepath.Join(d.opts.Directory, d.folderName(album, format))
	d.printf("%s - %s (%s) → %s\n", album.Artist, album.FullTitle(), format, dir)

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{Failed: len(album.Tracks)}, fmt.Errorf("download: %w", err)
	}
	art := d.artwork(dir)
	defer art.remove()
	art.save(ctx, album)

	result := Result{Dir: dir}
	var failures []error
	var names []string
	perMedium := trackTotals(album)
	d.totals[album.ID] = perMedium
	for i := range album.Tracks {
		track := &album.Tracks[i]
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(failures, err)...)
		}
		if !track.Streamable {
			d.printf("  [%d/%d] %s: not streamable on this account\n", i+1, len(album.Tracks), track.FullTitle())
			result.Failed++
			failures = append(failures, fmt.Errorf("%s: %s: %w", album.FullTitle(), track.FullTitle(), qobuz.ErrUnavailable))
			continue
		}
		rel := d.trackPath(album, track, format, perMedium[track.Medium], naming.Variables{})
		outcome, err := d.fetchTrack(ctx, track, format, filepath.Join(dir, rel), art.of(album),
			fmt.Sprintf("[%d/%d]", i+1, len(album.Tracks)), tagsFor(album, track, perMedium[track.Medium]))
		result.Add(outcome)
		if outcome.Failed == 0 && !slices.Contains(names, rel) {
			names = append(names, rel)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %s: %w", album.FullTitle(), rel, err))
		}
	}

	if d.opts.AlbumM3U && len(names) > 0 {
		if err := writeM3U(filepath.Join(dir, filepath.Base(dir)+".m3u"), names); err != nil {
			failures = append(failures, err)
		}
	}
	if len(failures) == 0 {
		if err := d.opts.History.Add("album", album.ID); err != nil {
			return result, err
		}
	}
	return result, errors.Join(failures...)
}

// TrackByID fetches one track and downloads it into its album's folder.
func (d *Downloader) TrackByID(ctx context.Context, id string) (Result, error) {
	track, err := d.opts.Client.Track(ctx, id)
	if err != nil {
		return Result{}, err
	}
	if d.opts.History.Has("track", track.ID) {
		d.printf("skipping %s: already downloaded (see history)\n", track.FullTitle())
		return Result{Skipped: 1}, nil
	}
	album := track.Album
	format, err := d.format(album)
	if err != nil {
		return Result{Failed: 1}, fmt.Errorf("%s: %s: %w", album.FullTitle(), track.FullTitle(), err)
	}
	dir := filepath.Join(d.opts.Directory, d.folderName(album, format))
	d.printf("%s - %s (%s) → %s\n", album.Artist, track.FullTitle(), format, dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{}, fmt.Errorf("download: %w", err)
	}
	art := d.artwork(dir)
	defer art.remove()
	art.save(ctx, album)

	total := d.trackTotal(ctx, album, track)
	rel := d.trackPath(album, track, format, total, naming.Variables{})
	result, err := d.fetchTrack(ctx, track, format, filepath.Join(dir, rel), art.of(album), "", tagsFor(album, track, total))
	result.Dir = dir
	if err != nil {
		return result, fmt.Errorf("%s: %s: %w", album.FullTitle(), rel, err)
	}
	return result, d.opts.History.Add("track", track.ID)
}

// PlaylistByID fetches a playlist and downloads it.
func (d *Downloader) PlaylistByID(ctx context.Context, id string) (Result, error) {
	playlist, err := d.opts.Client.Playlist(ctx, id)
	if err != nil {
		return Result{}, err
	}
	return d.Playlist(ctx, playlist)
}

// Playlist downloads every track into one folder named after the playlist, numbered in
// playlist order, and writes an .m3u beside them unless told not to. The tracks are tagged
// with their own albums, so the folder plays as a playlist and each file still says where
// it came from.
func (d *Downloader) Playlist(ctx context.Context, playlist *qobuz.Playlist) (Result, error) {
	dir := filepath.Join(d.opts.Directory, naming.Sanitize(playlist.Name))
	d.printf("playlist %s (%d tracks) → %s\n", playlist.Name, len(playlist.Tracks), dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{}, fmt.Errorf("download: %w", err)
	}

	// Only to embed: the folder holds tracks from many albums and has no cover of its own.
	art := d.artwork(dir)
	defer art.remove()

	result := Result{Dir: dir}
	var failures []error
	var names []string
	for i := range playlist.Tracks {
		track := &playlist.Tracks[i]
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(failures, err)...)
		}
		if track.Album == nil {
			failures = append(failures, fmt.Errorf("%s: carries no album", track.FullTitle()))
			result.Failed++
			continue
		}
		album := track.Album
		if !track.Streamable {
			d.printf("  [%d/%d] %s: not streamable on this account\n", i+1, len(playlist.Tracks), track.FullTitle())
			result.Failed++
			failures = append(failures, fmt.Errorf("%s: %s: %w", album.FullTitle(), track.FullTitle(), qobuz.ErrUnavailable))
			continue
		}
		format, err := d.format(album)
		if err != nil {
			d.printf("  [%d/%d] %s: %v\n", i+1, len(playlist.Tracks), track.FullTitle(), err)
			result.Failed++
			failures = append(failures, fmt.Errorf("%s: %s: %w", album.FullTitle(), track.FullTitle(), err))
			continue
		}
		extra := naming.Variables{
			"playlist":      playlist.Name,
			"playlistindex": naming.Number(i+1, len(playlist.Tracks)),
			"tracknumber":   naming.Number(i+1, len(playlist.Tracks)),
		}
		total := d.trackTotal(ctx, album, track)
		rel := d.trackPath(album, track, format, total, extra)
		outcome, err := d.fetchTrack(ctx, track, format, filepath.Join(dir, rel), art.of(album),
			fmt.Sprintf("[%d/%d]", i+1, len(playlist.Tracks)), tagsFor(album, track, total))
		result.Add(outcome)
		if outcome.Failed == 0 && !slices.Contains(names, rel) {
			names = append(names, rel)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %s: %w", album.FullTitle(), rel, err))
		}
	}
	if !d.opts.NoPlaylistM3U && len(names) > 0 {
		if err := writeM3U(filepath.Join(dir, naming.Sanitize(playlist.Name)+".m3u"), names); err != nil {
			failures = append(failures, err)
		}
	}
	return result, errors.Join(failures...)
}

// ArtistByID downloads an artist's discography, one folder per album.
func (d *Downloader) ArtistByID(ctx context.Context, id string) (Result, error) {
	artist, err := d.opts.Client.Artist(ctx, id)
	if err != nil {
		return Result{}, err
	}
	d.printf("artist %s: %d albums\n", artist.Name, len(artist.Albums))
	return d.albums(ctx, artist.Albums, artist.Name)
}

// LabelByID downloads a label's whole catalogue, one folder per album.
func (d *Downloader) LabelByID(ctx context.Context, id string) (Result, error) {
	label, err := d.opts.Client.Label(ctx, id)
	if err != nil {
		return Result{}, err
	}
	d.printf("label %s: %d albums\n", label.Name, len(label.Albums))
	return d.albums(ctx, label.Albums, "")
}

// albums downloads a discography. Each album's listing is read first, since what the
// artist or label page carries has no tracks and, on the live API, no release type either.
func (d *Downloader) albums(ctx context.Context, albums []qobuz.Album, artist string) (Result, error) {
	var result Result
	var failures []error
	for i := range albums {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(failures, err)...)
		}
		summary := &albums[i]
		if !summary.Streamable {
			d.printf("skipping %s: not streamable\n", summary.FullTitle())
			continue
		}
		tracks := max(summary.TrackCount, 1)
		if d.opts.History.Has("album", summary.ID) {
			d.printf("skipping %s: already downloaded (see history)\n", summary.FullTitle())
			result.Skipped += tracks
			continue
		}
		full, err := d.opts.Client.Album(ctx, summary.ID)
		if err != nil {
			result.Failed += tracks
			failures = append(failures, fmt.Errorf("%s: %w", summary.FullTitle(), err))
			continue
		}
		if d.opts.AlbumsOnly && !IsAlbum(full, artist) {
			d.printf("skipping %s: not a full album by %s\n", full.FullTitle(), cmp.Or(artist, "one artist"))
			continue
		}
		outcome, err := d.Album(ctx, full)
		result.Add(outcome)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return result, errors.Join(failures...)
}

// epOrSingle takes "single" only where the store marks one, in brackets as in "Title (Single
// Version)" or at the end as in "Title - Single": the word is in the title of many an album.
var epOrSingle = regexp.MustCompile(`(?i)\bEP\b|[(\[][^()\[\]]*\bsingle\b[^()\[\]]*[)\]]|\s[-–]\s*single$`)

// IsAlbum reports whether a release counts as a proper album by the named artist: not a
// single or an EP, and not a compilation credited to various artists. Qobuz's own release
// type is used where it says one; the title is read where it does not. artist may be empty,
// in which case a release by anyone but Various Artists counts.
func IsAlbum(album *qobuz.Album, artist string) bool {
	switch strings.ToLower(album.ReleaseType) {
	case "single", "ep", "epmini", "epsingle":
		return false
	case "":
		if epOrSingle.MatchString(album.FullTitle()) {
			return false
		}
	}
	if strings.EqualFold(album.Artist, "Various Artists") {
		return false
	}
	if artist != "" && !strings.EqualFold(album.Artist, artist) {
		return false
	}
	return true
}

// fetchTrack writes one track, tags it, and reports what happened on Out. A file already
// there is left alone: it was either downloaded before or put there on purpose. Unless it is
// another track's, given the name by this run or tagged as one by an earlier run, in which
// case this one has nowhere to go. cover is only called for a track that is to be written.
func (d *Downloader) fetchTrack(ctx context.Context, track *qobuz.Track, format qobuz.Format,
	path string, cover func(context.Context) []byte, label string, tags *tag.Tags) (Result, error) {
	name := filepath.Base(path)
	info, err := os.Stat(path)
	exists := err == nil && info.Size() > 0
	id, given := d.given[path]
	if given && id != track.ID || !given && exists && isAnotherTrack(path, tags) {
		d.printf("  %s %s: failed: %v\n", label, name, errNameTaken)
		return Result{Failed: 1}, errNameTaken
	}
	if exists {
		d.given[path] = track.ID
		d.printf("  %s %s: already on disk\n", label, name)
		return Result{Skipped: 1}, nil
	}

	tags.Cover = cover(ctx)
	progress := d.progress(label, name)
	file, err := d.opts.Client.Fetch(ctx, track.ID, format, path, progress.report)
	if err != nil {
		progress.done("failed: " + err.Error())
		return Result{Failed: 1}, err
	}

	if err := tag.Write(path, tags); err != nil {
		progress.done("failed: not tagged: " + err.Error())
		// Left in place, it would pass for a finished track on the next run.
		return Result{Failed: 1}, errors.Join(err, os.Remove(path))
	}
	d.given[path] = track.ID
	progress.done(describe(file))
	return Result{Downloaded: 1}, nil
}

// isAnotherTrack reports whether the file at path is tagged as a different track from the one
// tags describes. A file that does not say, or cannot be read, is not known to be one.
func isAnotherTrack(path string, tags *tag.Tags) bool {
	isrc, upc, err := tag.Identifiers(path)
	differ := func(a, b string) bool { return a != "" && b != "" && a != b }
	return err == nil && (differ(isrc, tags.ISRC) || differ(upc, tags.UPC))
}

func describe(file *qobuz.File) string {
	if file.BitDepth > 0 && file.SampleRate > 0 {
		return fmt.Sprintf("%s %d-bit/%vkHz", file.Format, file.BitDepth, file.SampleRate)
	}
	return file.Format.String()
}

// artwork is the covers that the tracks going into one folder embed. Each is fetched once, when
// the first track needs it, and then waits on disk rather than in memory: a long playlist has
// hundreds of them. Artwork is not worth failing a download for.
type artwork struct {
	d   *Downloader
	dir string

	// paths is where each album's cover is, by album id: "" for one that could not be fetched.
	paths map[string]string

	// temporary is where the covers that are not to stay in dir wait until remove, "" until there
	// is one. It is outside the library, which a run that is killed would leave them in for good.
	temporary string
}

func (d *Downloader) artwork(dir string) *artwork {
	return &artwork{d: d, dir: dir, paths: map[string]string{}}
}

// save stores the album's cover beside the tracks, unless told not to or one is there already.
// One that this run did not save for this album may be of another that shares the folder, or the
// user's own, and is not what the tracks embed.
func (a *artwork) save(ctx context.Context, album *qobuz.Album) {
	if a.d.opts.NoCover || album.Image == "" {
		return
	}
	path := filepath.Join(a.dir, CoverName)
	if _, err := os.Stat(path); err == nil {
		if a.d.saved[path] == album.ID {
			a.paths[album.ID] = path
		}
		return
	}
	a.fetch(ctx, album, path)
	a.d.saved[path] = album.ID
}

func (a *artwork) fetch(ctx context.Context, album *qobuz.Album, path string) {
	if err := a.d.opts.Client.SaveImage(ctx, album.Image, a.d.opts.CoverSize, path); err != nil {
		a.d.printf("  cover: %v\n", err)
		path = ""
	}
	a.paths[album.ID] = path
}

// of returns what reads the album's cover to embed, nil when there is none or none is wanted.
func (a *artwork) of(album *qobuz.Album) func(context.Context) []byte {
	return func(ctx context.Context) []byte {
		if !a.d.opts.EmbedArt || album.Image == "" {
			return nil
		}
		if _, fetched := a.paths[album.ID]; !fetched {
			a.fetchTemporary(ctx, album)
		}
		data, err := os.ReadFile(a.paths[album.ID])
		if err != nil {
			return nil
		}
		return data
	}
}

// fetchTemporary fetches a cover only to embed it. A cover.jpg in the folder is neither read nor
// touched for it: it is not this run's.
func (a *artwork) fetchTemporary(ctx context.Context, album *qobuz.Album) {
	if a.temporary == "" {
		dir, err := os.MkdirTemp("", "qoget-covers-")
		if err != nil {
			a.d.printf("  cover: %v\n", err)
			a.paths[album.ID] = ""
			return
		}
		a.temporary = dir
	}
	a.fetch(ctx, album, filepath.Join(a.temporary, naming.Sanitize(album.ID)+".jpg"))
}

func (a *artwork) remove() {
	_ = os.RemoveAll(a.temporary)
}

// format is what an album's tracks are asked for in: the quality wanted, lowered to what the
// album offers unless NoFallback refuses that.
func (d *Downloader) format(album *qobuz.Album) (qobuz.Format, error) {
	offered := qobuz.Clamp(d.opts.Quality, album)
	if d.opts.NoFallback && offered != d.opts.Quality {
		return 0, fmt.Errorf("offered in %s, not in the %s asked for", offered, d.opts.Quality)
	}
	return offered, nil
}

// folderName expands the folder template for an album at the quality it will be fetched at.
func (d *Downloader) folderName(album *qobuz.Album, format qobuz.Format) string {
	template := d.opts.FolderFormat
	if format == qobuz.FormatMP3 && template == naming.DefaultFolder {
		template = DefaultFolderMP3
	}
	return naming.Expand(template, d.variables(album, nil, format, album.TrackCount))
}

// trackPath is the file's path inside the album folder: a "Disc N" folder on a multi-disc
// album, then the track template and the container's extension.
func (d *Downloader) trackPath(album *qobuz.Album, track *qobuz.Track, format qobuz.Format, total int, extra naming.Variables) string {
	vars := d.variables(album, track, format, total)
	maps.Copy(vars, extra)
	name := naming.Expand(d.opts.TrackFormat, vars) + "." + format.Extension()
	// A playlist, which is what passes extra, is one flat folder whatever discs its tracks
	// came from.
	if album.MediaCount > 1 && len(extra) == 0 {
		return filepath.Join("Disc "+strconv.Itoa(track.Medium), name)
	}
	return name
}

// variables is everything a template may name, for an album and optionally one track of it.
func (d *Downloader) variables(album *qobuz.Album, track *qobuz.Track, format qobuz.Format, total int) naming.Variables {
	depth, sampleRate := delivered(album, format)
	vars := naming.Variables{
		"artist":        album.Artist,
		"albumartist":   album.Artist,
		"album":         album.FullTitle(),
		"version":       album.Version,
		"year":          album.Year(),
		"date":          album.Date,
		"label":         album.Label,
		"genre":         album.Genre,
		"bit_depth":     strconv.Itoa(depth),
		"sampling_rate": fmt.Sprint(sampleRate),
		"quality":       format.String(),
		"id":            album.ID,
		"upc":           album.UPC,
		"disctotal":     strconv.Itoa(max(album.MediaCount, 1)),
		"tracktotal":    strconv.Itoa(total),
	}
	if track != nil {
		vars["tracknumber"] = naming.Number(track.Position, total)
		vars["tracktitle"] = track.FullTitle()
		vars["trackartist"] = cmp.Or(track.Performer, album.Artist)
		vars["composer"] = track.Composer
		vars["discnumber"] = strconv.Itoa(track.Medium)
	}
	return vars
}

// delivered is the bit depth and sampling rate the files will carry: the master's, lowered
// to what the format allows.
func delivered(album *qobuz.Album, format qobuz.Format) (int, float64) {
	depth, sampleRate := album.MaxBitDepth, album.MaxSampleRate
	if sampleRate == 0 {
		sampleRate = 44.1
	}
	switch format {
	case qobuz.FormatMP3, qobuz.FormatFLAC:
		return 16, 44.1
	case qobuz.FormatFLAC96:
		return min(depth, 24), min(sampleRate, 96)
	}
	return depth, sampleRate
}

// tagsFor is what a track is tagged with, from what Qobuz said about it and its album.
func tagsFor(album *qobuz.Album, track *qobuz.Track, total int) *tag.Tags {
	return &tag.Tags{
		Title:       track.FullTitle(),
		Artist:      cmp.Or(track.Performer, album.Artist),
		Album:       album.FullTitle(),
		AlbumArtist: album.Artist,
		Composer:    track.Composer,
		Genre:       album.Genre,
		Date:        album.Date,
		Label:       album.Label,
		Copyright:   track.Copyright,
		ISRC:        track.ISRC,
		UPC:         album.UPC,
		TrackNumber: track.Position,
		TrackTotal:  total,
		DiscNumber:  track.Medium,
		DiscTotal:   max(album.MediaCount, 1),
	}
}

// trackTotals counts the tracks on each medium, which is what TRACKTOTAL means on a
// multi-disc album.
func trackTotals(album *qobuz.Album) map[int]int {
	totals := map[int]int{}
	for _, track := range album.Tracks {
		totals[track.Medium]++
	}
	return totals
}

// trackTotal is the trackTotals count for a track read on its own, whose album comes without
// its listing. On a multi-disc album that is worth a request, so that the track is named and
// tagged as a download of the album would; failing that, it is the whole album's count.
func (d *Downloader) trackTotal(ctx context.Context, album *qobuz.Album, track *qobuz.Track) int {
	if album.MediaCount <= 1 {
		return album.TrackCount
	}
	totals, read := d.totals[album.ID]
	if !read {
		if full, err := d.opts.Client.Album(ctx, album.ID); err == nil {
			totals = trackTotals(full)
		}
		d.totals[album.ID] = totals
	}
	return cmp.Or(totals[track.Medium], album.TrackCount)
}

// writeM3U lists the given files, relative to the playlist's own folder.
func writeM3U(path string, names []string) error {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, name := range names {
		if strings.HasPrefix(name, "#") {
			b.WriteString("./") // the line would be a comment
		}
		b.WriteString(filepath.ToSlash(name))
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("download: write %s: %w", path, err)
	}
	return nil
}

func (d *Downloader) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(d.opts.Out, format, args...)
}

// progressLine is one track's line of output: redrawn in place on a terminal, printed once
// when it starts and once when it ends otherwise.
type progressLine struct {
	d     *Downloader
	label string
	name  string
	last  time.Time
}

func (d *Downloader) progress(label, name string) *progressLine {
	p := &progressLine{d: d, label: label, name: name}
	if !d.opts.Interactive {
		d.printf("  %s %s ...\n", label, name)
	}
	return p
}

func (p *progressLine) report(written, total int64) {
	if !p.d.opts.Interactive || time.Since(p.last) < 100*time.Millisecond {
		return
	}
	p.last = time.Now()
	percent := ""
	if total > 0 {
		percent = fmt.Sprintf("  %3d%%", written*100/total)
	}
	// The name comes last because a narrow terminal cuts the end off.
	p.d.printf("\r%s", fit(fmt.Sprintf("  %s%s  %s  %s", p.label, percent, size(written), p.name), p.d.columns()-1))
}

func (p *progressLine) done(outcome string) {
	if p.d.opts.Interactive {
		p.d.printf("\r%s\r", fit("", p.d.columns()-1))
	}
	p.d.printf("  %s %s  %s\n", p.label, p.name, outcome)
}

// columns is the width of the terminal Out is, 80 when it does not say.
func (d *Downloader) columns() int {
	if f, ok := d.opts.Out.(*os.File); ok {
		if width, _, err := term.GetSize(int(f.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 80
}

// fit makes line exactly columns wide, cut or padded with spaces, so that it covers what \r goes
// back over and never wraps. Not every Windows console reads the escape codes that would do it.
func fit(line string, columns int) string {
	var b strings.Builder
	for _, r := range line {
		width := 1
		if r >= 0x2E80 { // where the East Asian characters begin, which take two
			width = 2
		}
		if width > columns {
			break
		}
		b.WriteRune(r)
		columns -= width
	}
	return b.String() + strings.Repeat(" ", columns)
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
