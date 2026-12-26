package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/davidetoniatti/qoget/internal/config"
	"github.com/davidetoniatti/qoget/internal/history"
	"github.com/davidetoniatti/qoget/internal/link"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

// TestMain keeps every test off the network: a request nobody stubbed fails. Streams and
// covers do not go through http.DefaultTransport, but they do through the proxy of the
// environment: here one that refuses, which net/http never uses for this machine.
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		_ = os.Setenv(name, "http://127.0.0.1:1")
	}
	for _, name := range []string{"NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		_ = os.Unsetenv(name)
	}
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("test: no network")
	})
	os.Exit(m.Run())
}

func TestSelection(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []int
	}{
		{"1", []int{0}},
		{"1,3-5", []int{0, 2, 3, 4}},
		{"2 2 1", []int{1, 0}},
		{"all", []int{0, 1, 2, 3, 4}},
		{"q", nil},
		{"", nil},
	} {
		got, err := selection(tc.in, 5)
		if err != nil {
			t.Errorf("selection(%q): %v", tc.in, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("selection(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	for _, in := range []string{"0", "6", "3-2", "x", "1,,y"} {
		if _, err := selection(in, 5); err == nil {
			t.Errorf("selection(%q) should have failed", in)
		}
	}
}

func TestResolveTargetsReadsFilesAndURLs(t *testing.T) {
	list := filepath.Join(t.TempDir(), "urls.txt")
	if err := os.WriteFile(list, []byte("\ufeff# comment\nhttps://open.qobuz.com/album/a1\n\ntrack:200000001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	links, err := resolveTargets([]string{"https://www.qobuz.com/it-it/interpreter/some-artist/123456", list})
	if err != nil {
		t.Fatal(err)
	}
	want := []link.Link{{Kind: link.Artist, ID: "123456"}, {Kind: link.Album, ID: "a1"}, {Kind: link.Track, ID: "200000001"}}
	if !slices.Equal(links, want) {
		t.Errorf("links = %+v, want %+v", links, want)
	}

	for _, mistyped := range []string{"https://example.com/x", "https://open.qobuz.com/albun/a1"} {
		_, err := resolveTargets([]string{mistyped})
		if err == nil || strings.Contains(err.Error(), "file") || strings.Count(err.Error(), mistyped) > 1 {
			t.Errorf("%s: err = %v, want it refused as a URL, named once", mistyped, err)
		}
	}
	missing := filepath.Join(t.TempDir(), "missing.txt")
	if _, err := resolveTargets([]string{missing}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want to be told the file is missing", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.txt")
	_ = os.WriteFile(bad, []byte("https://open.qobuz.com/album/a1\nnot a url\n"), 0o644)
	if _, err := resolveTargets([]string{bad}); err == nil || !strings.Contains(err.Error(), "bad.txt:2") {
		t.Errorf("a bad line should be reported with its number: %v", err)
	}
}

func TestRunWithoutArgumentsPrintsUsage(t *testing.T) {
	var out strings.Builder
	if err := run(nil, strings.NewReader(""), &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Commands:") {
		t.Errorf("usage = %q", out.String())
	}
	if err := run([]string{"nonsense"}, strings.NewReader(""), &out, &out); err == nil {
		t.Error("an unknown command should fail")
	}
}

func TestFlagsMayFollowTheArguments(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		quality    string
		albumsOnly bool
		want       []string
	}{
		{[]string{"-q", "mp3-320", "a", "b"}, "mp3-320", false, []string{"a", "b"}},
		{[]string{"a", "-q", "mp3-320"}, "mp3-320", false, []string{"a"}},
		{[]string{"a", "-albums-only", "b", "-q=flac-16", "c"}, "flac-16", true, []string{"a", "b", "c"}},
		{[]string{"a", "--", "-q", "b"}, "", false, []string{"a", "-q", "b"}},
		{[]string{"--", "a", "--", "-q"}, "", false, []string{"a", "--", "-q"}},
		{[]string{"a", "-", "-albums-only"}, "", true, []string{"a", "-"}},
		{nil, "", false, nil},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		quality := fs.String("q", "", "")
		albumsOnly := fs.Bool("albums-only", false, "")
		got, err := parseArgs(fs, tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if !slices.Equal(got, tc.want) || *quality != tc.quality || *albumsOnly != tc.albumsOnly {
			t.Errorf("parseArgs(%q) = %q, -q %q, -albums-only %v", tc.args, got, *quality, *albumsOnly)
		}
	}

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := parseArgs(fs, []string{"a", "-nonsense"}); err == nil {
		t.Error("an unknown flag after an argument should be refused")
	}
}

func TestCommandsTakeFlagsAfterTheArguments(t *testing.T) {
	for name, command := range map[string]func(*environment, context.Context, []string) error{
		"dl":     (*environment).download,
		"search": (*environment).search,
		"lucky":  (*environment).lucky,
		"info":   (*environment).info,
	} {
		env, out := testEnvironment(t, strings.NewReader(""))
		// A quality nobody sells stops the command before it asks Qobuz for anything, and
		// only if the flag was read as one.
		err := command(env, context.Background(), []string{"track:1", "-q", "nonsense"})
		if err == nil || !strings.Contains(err.Error(), "nonsense") || strings.Contains(err.Error(), "-q") {
			t.Errorf("%s: err = %v, want the quality refused", name, err)
		}
		if err := command(env, context.Background(), []string{"track:1", "-h"}); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: err = %v, want the help", name, err)
		}
		// main prints the error, so the command prints the usage alone.
		out.Reset()
		err = command(env, context.Background(), []string{"track:1", "-nonsense"})
		if err == nil || strings.Contains(out.String(), err.Error()) || !strings.Contains(out.String(), "-albums-only") {
			t.Errorf("%s: err = %v, want it refused with the usage and the error left to main:\n%s", name, err, out)
		}
	}
}

// A quality lower than asked for shows in what the album offers, or only once the stream is
// asked for; -no-fallback must refuse both.
func TestNoFallbackFetchesNothingLower(t *testing.T) {
	// Streams do not go through http.DefaultTransport, so a server on this machine has them.
	var streams atomic.Int32
	audio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streams.Add(1)
		_, _ = w.Write(qobuztest.FixtureBytes("blank.flac"))
	}))
	defer audio.Close()

	for name, album := range map[string]string{
		"offered":   `"maximum_bit_depth":16,"maximum_sampling_rate":44.1`,
		"delivered": `"maximum_bit_depth":24,"maximum_sampling_rate":192,"hires_streamable":true`,
	} {
		t.Run(name, func(t *testing.T) {
			// One answer serves both calls: the album, and the stream of its track.
			stubQobuz(t, `{"id":"a1","title":"Some Album","streamable":true,`+album+`,
				"tracks":{"items":[{"id":1,"title":"Some Track","track_number":1,"streamable":true}]},
				"url":"`+audio.URL+`","format_id":6}`)
			streams.Store(0)
			env, out := testEnvironment(t, strings.NewReader(""))
			err := env.download(context.Background(), []string{"album:a1", "-no-cover", "-no-fallback"})
			if err == nil || streams.Load() != 0 || !strings.Contains(out.String(), "flac-16, not") || !strings.Contains(out.String(), " 1 failed") {
				t.Errorf("err = %v, %d streams fetched, want the quality refused:\n%s", err, streams.Load(), out)
			}

			env, out = testEnvironment(t, strings.NewReader(""))
			err = env.download(context.Background(), []string{"album:a1", "-no-cover"})
			if err != nil || streams.Load() != 1 {
				t.Errorf("without the flag: err = %v, %d streams fetched, want 1:\n%s", err, streams.Load(), out)
			}
		})
	}
}

// The shell leaves the ~ of "-d=~/music" alone, as it does one in the settings.
func TestDirectoryMayStartAtHome(t *testing.T) {
	audio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(qobuztest.FixtureBytes("blank.flac"))
	}))
	defer audio.Close()
	stubQobuz(t, `{"id":"a1","title":"Some Album","streamable":true,
		"tracks":{"items":[{"id":1,"title":"Some Track","track_number":1,"streamable":true}]},
		"url":"`+audio.URL+`","format_id":6}`)

	for name, tc := range map[string]struct {
		environment string
		args        []string
	}{
		"flag":        {"", []string{"-d=~/music"}},
		"environment": {"~/music", nil},
	} {
		t.Run(name, func(t *testing.T) {
			env, out := testEnvironment(t, strings.NewReader(""))
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("QOGET_DIRECTORY", tc.environment)
			t.Chdir(t.TempDir())
			if err := env.download(context.Background(), append(tc.args, "-no-cover", "album:a1")); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if tracks, _ := filepath.Glob(filepath.Join(home, "music", "*", "*.flac")); len(tracks) != 1 {
				t.Errorf("%d tracks in ~/music, want 1:\n%s", len(tracks), out)
			}
		})
	}
}

// Without a home directory the token, the history and the music would land wherever qoget was
// started; it stops instead, unless told where they go or needing none of them.
func TestNothingFallsBackToTheCurrentDirectory(t *testing.T) {
	stubQobuz(t, `{"id":1,"title":"Some Track","tracks":{"items":[]},"albums":{"items":[{"id":"a1","title":"Some Album"}]}}`)
	elsewhere := t.TempDir()
	for _, tc := range []struct {
		settings, configHome string
		args                 []string
		refused              bool
	}{
		{"", "", []string{"help"}, false},
		{"", "", []string{"version"}, false},
		{"", "", []string{"nonsense"}, false},
		{"", "", []string{"dl", "-h"}, false},
		{"", "", []string{"login", "-h"}, false},
		{"", "", []string{"config"}, false},
		{"", "", []string{"config", "-h"}, false},
		{"", "", []string{"config", "nonsense"}, false},
		{"", "", []string{"login", "-token", "tok"}, true},
		{"", "", []string{"config", "path"}, true},
		{"", "", []string{"config", "show"}, true},
		{"", "", []string{"config", "reset"}, true},
		{"", "", []string{"dl", "-d", elsewhere, "-no-db", "track:1"}, true},
		{"", "", []string{"config", "set", "limit", "5"}, true},
		{"", "", []string{"history"}, true},
		{"config.json", "", []string{"config", "set", "limit", "5"}, false},
		{"config.json", "", []string{"history"}, true},
		{"config.json", "", []string{"info", "track:1"}, false},
		{"config.json", "", []string{"search", "song"}, false},
		{"config.json", "", []string{"lucky", "song"}, true},
		{"config.json", "", []string{"dl", "-d", elsewhere, "track:1"}, true},
		{"config.json", "", []string{"dl", "-d", elsewhere, "-no-db", "track:1"}, false},
		{"", "xdg", []string{"config", "set", "limit", "5"}, false},
		{"", "xdg", []string{"config", "show"}, false},
		{"", "xdg", []string{"history"}, false},
		{"", "xdg", []string{"dl", "-d", elsewhere, "track:1"}, false},
		{"", "xdg", []string{"dl", "track:1"}, true},
	} {
		dir := t.TempDir()
		for name, value := range map[string]string{"QOGET_CONFIG": tc.settings, "XDG_CONFIG_HOME": tc.configHome} {
			if value != "" {
				value = filepath.Join(dir, value)
			}
			t.Setenv(name, value)
		}
		for _, name := range []string{"HOME", "USERPROFILE", "QOGET_QUALITY", "QOGET_DIRECTORY"} {
			t.Setenv(name, "")
		}
		t.Setenv("QOGET_AUTH_TOKEN", "tok")
		here := t.TempDir()
		t.Chdir(here)

		err := run(tc.args, strings.NewReader("q\n"), io.Discard, io.Discard)
		if refused := err != nil && strings.Contains(err.Error(), "no home directory"); refused != tc.refused {
			t.Errorf("%q with settings %q, config home %q: err = %v, want it refused: %v", tc.args, tc.settings, tc.configHome, err, tc.refused)
		}
		if entries, _ := os.ReadDir(here); len(entries) != 0 {
			t.Errorf("%q left %v in the current directory", tc.args, entries)
		}
	}
}

func TestLuckySearchesOnlyForTheQuery(t *testing.T) {
	requests := stubQobuz(t, `{"tracks":{"items":[]}}`)
	env, _ := testEnvironment(t, strings.NewReader(""))
	_ = env.lucky(context.Background(), []string{"song", "title", "-t", "track", "--", "-live"})
	if len(*requests) != 1 {
		t.Fatalf("%d requests, want 1", len(*requests))
	}
	u := (*requests)[0].URL
	if !strings.HasSuffix(u.Path, "/track/search") || u.Query().Get("query") != "song title -live" {
		t.Errorf("searched %s for %q", u.Path, u.Query().Get("query"))
	}
}

func TestSummaryCountsALinkThatCannotBeRead(t *testing.T) {
	// The waits between attempts pass on a fake clock.
	synctest.Test(t, func(t *testing.T) {
		env, out := testEnvironment(t, strings.NewReader(""))
		err := env.download(context.Background(), []string{"album:a1", "track:1"})
		if err == nil || !strings.Contains(out.String(), "0 downloaded, 0 skipped, 2 failed") {
			t.Errorf("err = %v, want both links counted as failed:\n%s", err, out)
		}
	})
}

// Qobuz is asked for a default number of results when given none, so neither zero nor less
// may reach it.
func TestSearchesRefuseANumberOfResultsBelowOne(t *testing.T) {
	requests := stubQobuz(t, `{"albums":{"items":[]}}`)
	env, _ := testEnvironment(t, strings.NewReader(""))
	for _, n := range []string{"0", "-3"} {
		if err := env.lucky(context.Background(), []string{"-n", n, "song"}); err == nil || !strings.Contains(err.Error(), "-n must be") {
			t.Errorf("lucky -n %s: err = %v, want the number refused", n, err)
		}
		if err := env.search(context.Background(), []string{"-l", n, "song"}); err == nil || !strings.Contains(err.Error(), "-l must be") {
			t.Errorf("search -l %s: err = %v, want the number refused", n, err)
		}
	}
	if len(*requests) != 0 {
		t.Errorf("%d requests, want none", len(*requests))
	}

	// The settings file may hold one too, which nobody typed.
	if err := os.WriteFile(env.configPath, []byte(`{"auth_token":"tok","limit":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.search(context.Background(), []string{"song"}); err != nil {
		t.Fatalf("search with a limit of 0 in the settings: %v", err)
	}
	if got := (*requests)[0].URL.Query().Get("limit"); got != "20" {
		t.Errorf("asked for %s results, want the default 20", got)
	}
}

func TestSearchNamesTheAlbumArtistOfATrackWithoutAPerformer(t *testing.T) {
	stubQobuz(t, `{"tracks":{"items":[
		{"id":1,"title":"First Song","album":{"id":"a1","title":"Some Album","artist":{"name":"Album Artist"}}},
		{"id":2,"title":"Second Song","performer":{"name":"Guest"},"album":{"id":"a1","title":"Some Album","artist":{"name":"Album Artist"}}}]}}`)
	env, out := testEnvironment(t, strings.NewReader("q\n"))
	if err := env.search(context.Background(), []string{"-t", "track", "song"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1. Album Artist - First Song", "2. Guest - Second Song"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

// cancelOn is an output that interrupts the command once it has printed some text.
type cancelOn struct {
	strings.Builder
	text   string
	cancel context.CancelFunc
}

func (c *cancelOn) Write(p []byte) (int, error) {
	if strings.Contains(string(p), c.text) {
		c.cancel()
	}
	return c.Builder.Write(p)
}

// The folder exists by the time the cover is fetched, but no track has been counted.
func TestSummaryCountsALinkInterruptedBeforeItsFirstTrack(t *testing.T) {
	stubQobuz(t, `{"id":"a1","title":"Some Album","streamable":true,"tracks":{"items":[{"id":1,"title":"Some Track","streamable":true}]}}`)
	env, _ := testEnvironment(t, strings.NewReader(""))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &cancelOn{text: "→", cancel: cancel}
	env.stdout = out
	err := env.download(ctx, []string{"album:a1"})
	if err == nil || !strings.Contains(out.String(), "0 downloaded, 0 skipped, 1 failed") {
		t.Errorf("err = %v, want the link counted as failed:\n%s", err, out)
	}
}

// An interruption may come while a link that has nothing left to fetch is ending well.
func TestInterruptFailsOnlyWithLinksLeft(t *testing.T) {
	requests := stubQobuz(t, `{"id":"a1","title":"Some Album","streamable":true,"tracks":{"items":[{"id":1,"title":"Some Track"}]}}`)
	for _, tc := range []struct {
		links []string
		fails bool
	}{
		{[]string{"album:a1", "album:a2"}, true},
		{[]string{"album:a1"}, false},
	} {
		*requests = nil
		env, _ := testEnvironment(t, strings.NewReader(""))
		path, err := config.HistoryPath()
		if err != nil {
			t.Fatal(err)
		}
		store, err := history.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Add("album", "a1"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		out := &cancelOn{text: "already downloaded", cancel: cancel}
		env.stdout = out
		err = env.download(ctx, tc.links)
		if (err != nil) != tc.fails || len(*requests) != 1 || ctx.Err() == nil {
			t.Errorf("%q: err = %v after %d requests, want a failure: %v\n%s", tc.links, err, len(*requests), tc.fails, out)
		}
		cancel()
	}
}
