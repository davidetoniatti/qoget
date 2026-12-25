// Package config is the settings file: where downloads go, what quality to ask for, how
// files are named, and the account token everything needs.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/davidetoniatti/qoget/internal/naming"
	"github.com/davidetoniatti/qoget/internal/qobuz"
)

// Config is the settings file. Field names are the keys `qoget config set` accepts.
type Config struct {
	// AuthToken is the account's X-User-Auth-Token, taken from a logged-in browser session.
	// Qobuz stopped accepting email and password from third parties in April 2026, so this
	// is the only credential there is.
	AuthToken string `json:"auth_token"`

	Directory    string `json:"directory"`
	Quality      string `json:"quality"`
	Limit        int    `json:"limit"`
	FolderFormat string `json:"folder_format"`
	TrackFormat  string `json:"track_format"`
	EmbedArt     bool   `json:"embed_art"`
	NoCover      bool   `json:"no_cover"`
	CoverSize    string `json:"cover_size"`
	AlbumM3U     bool   `json:"album_m3u"`
	NoM3U        bool   `json:"no_playlist_m3u"`
	NoFallback   bool   `json:"no_fallback"`
	AlbumsOnly   bool   `json:"albums_only"`
	NoHistory    bool   `json:"no_history"`
}

// Default is the configuration a fresh install runs with.
func Default() *Config {
	return &Config{
		Directory:    "~/Music/Qobuz Downloads",
		Quality:      "flac-24-192",
		Limit:        20,
		FolderFormat: naming.DefaultFolder,
		TrackFormat:  naming.DefaultTrack,
		CoverSize:    "max",
	}
}

// Path is where the settings file lives: $QOGET_CONFIG, else
// $XDG_CONFIG_HOME/qoget/config.json, else ~/.config/qoget/config.json.
func Path() (string, error) {
	if p := os.Getenv("QOGET_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Dir is the directory the settings and the download history live in. Without a home it is
// an error rather than the current directory, where the token could end up in a project.
func Dir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "qoget"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: no home directory to keep the settings and the history in (%w): set XDG_CONFIG_HOME", err)
	}
	return filepath.Join(home, ".config", "qoget"), nil
}

// HistoryPath is where the list of downloaded ids lives.
func HistoryPath() (string, error) {
	dir, err := Dir()
	return filepath.Join(dir, "downloaded.txt"), err
}

// LoadFile reads the settings at path over the defaults, as written there: it is what to
// change and Save. A missing file is the defaults.
func LoadFile(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return cfg, nil
}

// Load is the settings a run uses: LoadFile, then the environment (QOGET_AUTH_TOKEN,
// QOGET_QUALITY and QOGET_DIRECTORY override the file) and empty templates replaced by the
// defaults. Saving the result would write all that to the file.
func Load(path string) (*Config, error) {
	cfg, err := LoadFile(path)
	if err != nil {
		return nil, err
	}
	if v := os.Getenv("QOGET_AUTH_TOKEN"); v != "" {
		cfg.AuthToken = v
	}
	if v := os.Getenv("QOGET_QUALITY"); v != "" {
		cfg.Quality = v
	}
	if v := os.Getenv("QOGET_DIRECTORY"); v != "" {
		cfg.Directory = v
	}
	if cfg.FolderFormat == "" {
		cfg.FolderFormat = naming.DefaultFolder
	}
	if cfg.TrackFormat == "" {
		cfg.TrackFormat = naming.DefaultTrack
	}
	return cfg, nil
}

// Save writes the settings, readable by the owner only since they hold the token.
func Save(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := write(path, append(data, '\n')); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// BackUp copies the file at path to the same name plus .bak, as readable by the owner only as
// what Save writes, and returns the name it used: a backup already there may be the good one,
// so it is kept and the new one is numbered.
func BackUp(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	backup := path + ".bak"
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	for n := 2; errors.Is(err, os.ErrExist); n++ {
		backup = fmt.Sprintf("%s.bak.%d", path, n)
		f, err = os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("config: %w", errors.Join(err, os.Remove(backup)))
	}
	return backup, nil
}

// write puts data in the file at path, or in the one a link there points at. A file private
// to its owner is written in place, which keeps the owner and works where a rename does not: on
// a file mounted by itself, or in a read-only directory. The token must not enter one that
// others may read or have open, so that is replaced.
func write(path string, data []byte) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().Perm()&0o077 == 0 {
		return os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		return err
	}
	err = replace(path, data)
	if err != nil && runtime.GOOS != "windows" { // where the mode is made up and every file is replaced
		return fmt.Errorf("others can read %s, so it has to be replaced, and it cannot be (%w): make it private with chmod 600 and try again", path, err)
	}
	return err
}

// replace makes a new file beside the one at path, or the one a link there points at, and
// renames it over that.
func replace(path string, data []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(target), "config-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), target)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// Keys lists what Set accepts, sorted.
func Keys() []string {
	return slices.Sorted(maps.Keys(setters))
}

var setters = map[string]func(*Config, string) error{
	"auth_token":    func(c *Config, v string) error { c.AuthToken = v; return nil },
	"directory":     func(c *Config, v string) error { c.Directory = v; return nil },
	"folder_format": func(c *Config, v string) error { c.FolderFormat = v; return nil },
	"track_format":  func(c *Config, v string) error { c.TrackFormat = v; return nil },
	"quality": func(c *Config, v string) error {
		if _, err := qobuz.ParseFormat(v); err != nil {
			return err
		}
		c.Quality = v
		return nil
	},
	"cover_size": func(c *Config, v string) error {
		if _, err := qobuz.ParseCoverSize(v); err != nil {
			return err
		}
		c.CoverSize = v
		return nil
	},
	"limit": func(c *Config, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Errorf("limit must be a positive number, not %q", v)
		}
		c.Limit = n
		return nil
	},
	"embed_art":       boolSetter(func(c *Config, b bool) { c.EmbedArt = b }),
	"no_cover":        boolSetter(func(c *Config, b bool) { c.NoCover = b }),
	"album_m3u":       boolSetter(func(c *Config, b bool) { c.AlbumM3U = b }),
	"no_playlist_m3u": boolSetter(func(c *Config, b bool) { c.NoM3U = b }),
	"no_fallback":     boolSetter(func(c *Config, b bool) { c.NoFallback = b }),
	"albums_only":     boolSetter(func(c *Config, b bool) { c.AlbumsOnly = b }),
	"no_history":      boolSetter(func(c *Config, b bool) { c.NoHistory = b }),
}

func boolSetter(apply func(*Config, bool)) func(*Config, string) error {
	return func(c *Config, v string) error {
		b, err := strconv.ParseBool(strings.ToLower(v))
		if err != nil {
			return fmt.Errorf("expected true or false, not %q", v)
		}
		apply(c, b)
		return nil
	}
}

// Set changes one key from its textual value, as typed on the command line.
func (c *Config) Set(key, value string) error {
	setter, known := setters[strings.ToLower(key)]
	if !known {
		return fmt.Errorf("config: unknown key %q (one of %s)", key, strings.Join(Keys(), ", "))
	}
	return setter(c, value)
}

// Redacted is the configuration with the token hidden, for printing.
func (c *Config) Redacted() *Config {
	out := *c
	if out.AuthToken != "" {
		out.AuthToken = "<set, " + strconv.Itoa(len(c.AuthToken)) + " characters>"
	}
	return &out
}

// ExpandHome replaces the ~ a path may start with by the home directory.
func ExpandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: no home directory for %s (%w): give a full path", p, err)
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}
