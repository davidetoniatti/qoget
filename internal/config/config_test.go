package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/davidetoniatti/qoget/internal/config"
	"github.com/davidetoniatti/qoget/internal/naming"
)

func TestLoadMissingFileIsTheDefaults(t *testing.T) {
	t.Setenv("QOGET_AUTH_TOKEN", "")
	t.Setenv("QOGET_QUALITY", "")
	t.Setenv("QOGET_DIRECTORY", "")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Quality != "flac-24-192" || cfg.FolderFormat != naming.DefaultFolder || cfg.Limit != 20 {
		t.Errorf("defaults = %+v", cfg)
	}
}

func TestSaveLoadAndEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", "config.json")
	cfg := config.Default()
	for key, value := range map[string]string{"auth_token": "tok", "embed_art": "true", "limit": "5", "directory": "~/dl"} {
		if err := cfg.Set(key, value); err != nil {
			t.Fatalf("Set(%q): %v", key, err)
		}
	}
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no POSIX modes to check; everywhere else the file holds the token.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600: the file holds the token", info.Mode().Perm())
	}

	t.Setenv("QOGET_AUTH_TOKEN", "")
	t.Setenv("QOGET_QUALITY", "mp3-320")
	t.Setenv("QOGET_DIRECTORY", "")
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AuthToken != "tok" || !loaded.EmbedArt || loaded.Limit != 5 {
		t.Errorf("loaded = %+v", loaded)
	}
	if loaded.Quality != "mp3-320" {
		t.Errorf("quality = %q, want the environment to win", loaded.Quality)
	}
	home, _ := os.UserHomeDir()
	if dir, err := config.ExpandHome(loaded.Directory); err != nil || dir != filepath.Join(home, "dl") {
		t.Errorf("directory = %q, want ~ expanded (%v)", dir, err)
	}
	if red := loaded.Redacted(); strings.Contains(red.AuthToken, "tok") || !strings.Contains(red.AuthToken, "set") {
		t.Errorf("Redacted still shows the token: %q", red.AuthToken)
	}
}

// The token never goes into a file that others may already have open. A private one is written
// to as it is, and a settings file kept elsewhere through a link stays there.
func TestSaveOverAnExistingFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linked bool
		mode   os.FileMode // of the file there, 0 for none
	}{
		{"file", false, 0o644},
		{"private file", false, 0o600},
		{"link", true, 0o644},
		{"link to a private file", true, 0o600},
		{"link to nothing yet", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			file := path
			if tc.linked {
				file = filepath.Join(t.TempDir(), "dotfile.json")
				if err := os.Symlink(file, path); err != nil {
					t.Skip(err)
				}
			}
			before := filepath.Join(filepath.Dir(file), "before")
			if tc.mode != 0 {
				if err := os.WriteFile(file, []byte("{}"), tc.mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(file, before); err != nil {
					t.Skip(err)
				}
			}
			cfg := config.Default()
			cfg.AuthToken = "tok"
			if err := config.Save(path, cfg); err != nil {
				t.Fatal(err)
			}

			info, err := os.Lstat(file)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode() != 0o600 {
				t.Errorf("mode = %v, want a file only its owner reads", info.Mode())
			}
			if tc.mode != 0 {
				// Windows shows every file as open to others.
				inPlace := tc.mode == 0o600 && runtime.GOOS != "windows"
				if old, err := os.ReadFile(before); err != nil || (string(old) != "{}") != inPlace {
					t.Errorf("the old file holds %q, %v; want it written into: %v", old, err, inPlace)
				}
			}
			if loaded, err := config.LoadFile(path); err != nil || loaded.AuthToken != "tok" {
				t.Errorf("loaded = %+v, %v", loaded, err)
			}
			if _, err := os.Readlink(path); (err == nil) != tc.linked {
				t.Errorf("reading %s as a link: %v, want a link: %v", path, err, tc.linked)
			}
			if entries, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "*.tmp")); len(entries) != 0 {
				t.Errorf("left behind: %v", entries)
			}
		})
	}
}

// Where nothing can be put beside the file, only one that is private already can be saved.
func TestSaveInAReadOnlyDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if os.WriteFile(filepath.Join(dir, "other"), nil, 0o600) == nil {
		t.Skip("this user can write to a read-only directory")
	}
	cfg := config.Default()
	cfg.AuthToken = "tok"

	if err := config.Save(path, cfg); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("Save over a file others can read: %v, want an error that says chmod 600", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}" {
		t.Errorf("the file others can read now holds %q, %v", data, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(path, cfg); err != nil {
		t.Errorf("Save over a private file: %v", err)
	}
	if loaded, err := config.LoadFile(path); err != nil || loaded.AuthToken != "tok" {
		t.Errorf("loaded = %+v, %v", loaded, err)
	}
}

func TestSetRefusesBadValues(t *testing.T) {
	cfg := config.Default()
	for key, value := range map[string]string{"limit": "zero", "embed_art": "maybe", "quality": "flac24", "cover_size": "huge", "nonsense": "x"} {
		if err := cfg.Set(key, value); err == nil {
			t.Errorf("Set(%q, %q) should have failed", key, value)
		}
	}
	if *cfg != *config.Default() {
		t.Errorf("a refused value was kept: %+v", cfg)
	}
}
