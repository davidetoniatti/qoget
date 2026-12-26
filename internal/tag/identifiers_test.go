package tag_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
	"github.com/davidetoniatti/qoget/internal/tag"
)

func TestIdentifiers(t *testing.T) {
	flac := qobuztest.FixtureBytes("blank.flac")
	// A comment block that claims a vendor string of 4 GiB.
	corrupt := append([]byte("fLaC\x00\x00\x00\x22"), make([]byte, 34)...)
	corrupt = append(corrupt, "\x84\x00\x00\x08\xff\xff\xff\xff\xff\xff\xff\xff\xff\xf8"...)

	for _, tc := range []struct {
		name, file string
		content    []byte
		tagged     bool
		wantErr    bool
	}{
		{"flac", "a.flac", flac, true, false},
		{"mp3", "a.mp3", []byte("audio, longer than a header"), true, false},
		{"flac without tags", "a.flac", flac, false, false},
		{"mp3 without tags", "a.mp3", []byte("not a tag, but long enough for a header"), false, false},
		{"corrupt comment", "a.flac", corrupt, false, false},
		{"not a flac", "a.flac", []byte("junk"), false, true},
		{"another container", "a.ogg", []byte("OggS"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.file)
			if err := os.WriteFile(path, tc.content, 0o644); err != nil {
				t.Fatal(err)
			}
			var wantISRC, wantUPC string
			if tc.tagged {
				if err := tag.Write(path, sample()); err != nil {
					t.Fatal(err)
				}
				wantISRC, wantUPC = "XX0000000001", "0000000000002"
			}

			isrc, upc, err := tag.Identifiers(path)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want one: %v", err, tc.wantErr)
			}
			if isrc != wantISRC || upc != wantUPC {
				t.Errorf("Identifiers = %q, %q; want %q, %q", isrc, upc, wantISRC, wantUPC)
			}
		})
	}
}
