// Command qoget downloads music from Qobuz: albums, tracks, playlists, whole artist or
// label discographies, from a URL or a search.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/davidetoniatti/qoget/internal/config"
	"github.com/davidetoniatti/qoget/internal/download"
	"github.com/davidetoniatti/qoget/internal/history"
	"github.com/davidetoniatti/qoget/internal/qobuz"
)

const usage = `qoget downloads music from Qobuz.

Usage:
  qoget <command> [flags] [arguments]

Commands:
  dl       download albums, tracks, playlists, artists or labels from Qobuz URLs
  search   search Qobuz and pick what to download (alias: fun)
  lucky    download the first results of a search without asking
  info     show what a URL points at, without downloading
  login    store the account token and check it
  config   show or change the settings
  history  show or purge the list of what has been downloaded
  version  print the version

Run "qoget <command> -h" for the flags of one command.

To login, see "qoget login -h".
`

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "qoget:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	env := &environment{stdin: stdin, stdout: stdout, stderr: stderr}
	env.configPath, env.configErr = config.Path()
	switch command, rest := args[0], args[1:]; command {
	case "dl", "download":
		return env.download(ctx, rest)
	case "search", "fun":
		return env.search(ctx, rest)
	case "lucky":
		return env.lucky(ctx, rest)
	case "info":
		return env.info(ctx, rest)
	case "login":
		return env.login(ctx, rest)
	case "config":
		return env.configure(rest)
	case "history":
		return env.history(rest)
	case "version":
		fmt.Fprintln(stdout, versionString())
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", command)
	}
}

// environment is what every command runs against.
type environment struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	configPath     string
	// configErr is why there is no configPath. It stops the commands that use the settings, but
	// not their help.
	configErr error
}

// downloadFlags are the flags the downloading commands share. Each starts from the
// configuration, so a flag typed is a one-off and one saved with "config set" is the norm.
type downloadFlags struct {
	cfg     *config.Config
	ogCover bool
}

func (env *environment) newFlagSet(name, synopsis string) (*flag.FlagSet, *downloadFlags, error) {
	cfg, err := config.Load(env.configPath) // the defaults when there is no path, for the help
	if err != nil {
		return nil, nil, err
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	// Parse prints the error it returns, and main prints it too: only the usage is let through.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fs.SetOutput(env.stderr)
		fmt.Fprintf(env.stderr, "Usage: qoget %s\n\nFlags:\n", synopsis)
		fs.PrintDefaults()
		fmt.Fprint(env.stderr, "\nFlags may also follow the arguments. After \"--\" everything is an argument, even if it\nstarts with \"-\".\n")
	}

	f := &downloadFlags{cfg: cfg}
	fs.StringVar(&f.cfg.Quality, "q", cfg.Quality, "quality to ask for: flac-24-192, flac-24-96, flac-16, mp3-320 (or 27, 7, 6, 5)")
	fs.StringVar(&f.cfg.Directory, "d", cfg.Directory, "directory downloads go into")
	fs.BoolVar(&f.cfg.EmbedArt, "embed-art", cfg.EmbedArt, "embed the cover in every track")
	fs.BoolVar(&f.cfg.NoCover, "no-cover", cfg.NoCover, "save no cover.jpg beside the tracks")
	fs.BoolVar(&f.ogCover, "og-cover", false, "fetch the cover as the label supplied it (same as -cover-size org)")
	fs.StringVar(&f.cfg.CoverSize, "cover-size", cfg.CoverSize, "cover rendition: max (1400px), org (original), large (600px)")
	fs.BoolVar(&f.cfg.AlbumsOnly, "albums-only", cfg.AlbumsOnly, "for artists and labels: skip singles, EPs and various-artists compilations")
	fs.BoolVar(&f.cfg.NoHistory, "no-db", cfg.NoHistory, "ignore the history of what was downloaded (and do not add to it)")
	fs.BoolVar(&f.cfg.AlbumM3U, "m3u", cfg.AlbumM3U, "write an .m3u in every album folder")
	fs.BoolVar(&f.cfg.NoM3U, "no-m3u", cfg.NoM3U, "write no .m3u for playlists")
	fs.BoolVar(&f.cfg.NoFallback, "no-fallback", cfg.NoFallback, "refuse a lower quality than asked for instead of taking the best available")
	fs.StringVar(&f.cfg.FolderFormat, "folder-format", cfg.FolderFormat, "template for the album folder")
	fs.StringVar(&f.cfg.TrackFormat, "track-format", cfg.TrackFormat, "template for the track file")
	return fs, f, nil
}

// parseArgs parses args and returns the positional ones. The flag package stops at the first
// of those; flags are accepted after them too, up to a "--".
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		parsed := args[:len(args)-len(rest)]
		if len(rest) == 0 || len(parsed) > 0 && parsed[len(parsed)-1] == "--" {
			return append(positional, rest...), nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// session is what the commands that ask Qobuz for something share. The options still lack the
// directory and the history, which only a download needs: see downloader.
type session struct {
	cfg     *config.Config
	client  *qobuz.Client
	options download.Options
}

func (env *environment) session(f *downloadFlags) (*session, error) {
	if env.configErr != nil {
		return nil, env.configErr
	}
	if f.cfg.AuthToken == "" {
		return nil, errors.New("no account token: run \"qoget login\" first (or set QOGET_AUTH_TOKEN)")
	}
	format, err := qobuz.ParseFormat(f.cfg.Quality)
	if err != nil {
		return nil, err
	}
	if f.ogCover {
		f.cfg.CoverSize = string(qobuz.CoverOriginal)
	}
	coverSize, err := qobuz.ParseCoverSize(f.cfg.CoverSize)
	if err != nil {
		return nil, err
	}

	client := qobuz.New(qobuz.Options{
		AuthToken:  f.cfg.AuthToken,
		NoFallback: f.cfg.NoFallback,
	})
	return &session{cfg: f.cfg, client: client, options: download.Options{
		Client:        client,
		Quality:       format,
		NoFallback:    f.cfg.NoFallback,
		FolderFormat:  f.cfg.FolderFormat,
		TrackFormat:   f.cfg.TrackFormat,
		EmbedArt:      f.cfg.EmbedArt,
		NoCover:       f.cfg.NoCover,
		CoverSize:     coverSize,
		AlbumM3U:      f.cfg.AlbumM3U,
		NoPlaylistM3U: f.cfg.NoM3U,
		AlbumsOnly:    f.cfg.AlbumsOnly,
		Out:           env.stdout,
		Interactive:   isTerminal(env.stdout),
	}}, nil
}

func (s *session) downloader() (*download.Downloader, error) {
	options := s.options
	var err error
	if options.Directory, err = config.ExpandHome(s.cfg.Directory); err != nil {
		return nil, err
	}
	if !s.cfg.NoHistory {
		path, err := config.HistoryPath()
		if err != nil {
			return nil, err
		}
		if options.History, err = history.Open(path); err != nil {
			return nil, err
		}
	}
	return download.New(options)
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// report prints what a run did and turns its failures into the exit status.
func report(out io.Writer, result download.Result, err error) error {
	fmt.Fprintf(out, "\n%d downloaded, %d skipped, %d failed\n", result.Downloaded, result.Skipped, result.Failed)
	if err != nil {
		fmt.Fprintln(out)
		for _, line := range strings.Split(err.Error(), "\n") {
			fmt.Fprintln(out, "  "+line)
		}
		return errors.New("some downloads failed")
	}
	return nil
}

// version is set by the linker on a release build (-X main.version=...); a "go install"
// from the module proxy carries its version in the build info instead.
var version = "dev"

func versionString() string {
	v := version
	if v == "dev" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			v = info.Main.Version
		}
	}
	return "qoget " + v + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
}
