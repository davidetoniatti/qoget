package history_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/davidetoniatti/qoget/internal/history"
)

func TestHistoryRemembersAcrossOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "downloaded.txt")

	s, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Has("album", "a1") {
		t.Fatal("an empty history has nothing")
	}
	if err := s.Add("album", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("album", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("track", "t1"); err != nil {
		t.Fatal(err)
	}

	again, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Has("album", "a1") || !again.Has("track", "t1") || again.Has("track", "a1") {
		t.Errorf("reopened history lost entries")
	}
	if data, _ := os.ReadFile(path); string(data) != "album:a1\ntrack:t1\n" {
		t.Errorf("file = %q: a duplicate Add must not write twice", data)
	}

	if err := history.Purge(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("Purge should remove the file")
	}
	if err := history.Purge(path); err != nil {
		t.Errorf("purging twice: %v", err)
	}
}

func TestAddToAFileEditedByHand(t *testing.T) {
	for _, tc := range []struct{ content, want string }{
		{"album:a1", "album:a1\ntrack:t1\n"},
		{"album:a1\n", "album:a1\ntrack:t1\n"},
		{"album:a1\r\n", "album:a1\r\ntrack:t1\n"},
		{"album:a1\r\n  ", "album:a1\r\n  \ntrack:t1\n"},
		{"album:a1\n\n", "album:a1\n\ntrack:t1\n"},
		{"", "track:t1\n"},
	} {
		path := filepath.Join(t.TempDir(), "downloaded.txt")
		if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := history.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Add("track", "t1"); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(path); string(data) != tc.want {
			t.Errorf("Add to %q left %q, want %q", tc.content, data, tc.want)
		}
	}
}

func TestNilStoreIsHarmless(t *testing.T) {
	var s *history.Store
	if s.Has("album", "x") || s.Add("album", "x") != nil {
		t.Error("a nil store should remember nothing and fail nothing")
	}
}
