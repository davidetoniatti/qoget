package link_test

import (
	"testing"

	"github.com/davidetoniatti/qoget/internal/link"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want link.Link
	}{
		{"https://www.qobuz.com/it-it/album/some-album-some-artist/abcdefghijklm", link.Link{Kind: link.Album, ID: "abcdefghijklm"}},
		{"https://www.qobuz.com/us-en/album/third-album-third-artist/0000000000001?foo=bar", link.Link{Kind: link.Album, ID: "0000000000001"}},
		{"https://open.qobuz.com/album/abcdefghijklm", link.Link{Kind: link.Album, ID: "abcdefghijklm"}},
		{"https://play.qobuz.com/album/abcdefghijklm", link.Link{Kind: link.Album, ID: "abcdefghijklm"}},
		{"www.qobuz.com/it-it/album/x/abc", link.Link{Kind: link.Album, ID: "abc"}},
		{"https://www.qobuz.com/it-it/interpreter/some-artist/123456", link.Link{Kind: link.Artist, ID: "123456"}},
		{"https://open.qobuz.com/artist/123456", link.Link{Kind: link.Artist, ID: "123456"}},
		{"https://www.qobuz.com/it-it/label/some-label/7890", link.Link{Kind: link.Label, ID: "7890"}},
		{"https://open.qobuz.com/track/200000001", link.Link{Kind: link.Track, ID: "200000001"}},
		{"https://www.qobuz.com/it-it/track/200000001", link.Link{Kind: link.Track, ID: "200000001"}},
		{"https://open.qobuz.com/playlist/3000002", link.Link{Kind: link.Playlist, ID: "3000002"}},
		{"https://www.qobuz.com/it-it/playlist/some-playlist/3000001", link.Link{Kind: link.Playlist, ID: "3000001"}},
		{"https://www.qobuz.com/us-en/interpreter/some-artist/123456/page/2", link.Link{Kind: link.Artist, ID: "123456"}},
		{"https://www.qobuz.com/us-en/interpreter/some-artist/download-streaming-albums/123456/page/3/", link.Link{Kind: link.Artist, ID: "123456"}},
		{"https://www.qobuz.com/us-en/label/some-label/download-streaming-albums/7890/page/2", link.Link{Kind: link.Label, ID: "7890"}},
		{"https://www.qobuz.com/it-it/album/some-album/abcdefghijklm/page/2", link.Link{Kind: link.Album, ID: "abcdefghijklm"}},
		{"https://www.qobuz.com/it-it/playlist/some-playlist/3000001/page/2", link.Link{Kind: link.Playlist, ID: "3000001"}},
		{"https://open.qobuz.com/artist/123456/page/2", link.Link{Kind: link.Artist, ID: "123456"}},
		// Without an id the slug stands in for it, as it does without the suffix; never the page number.
		{"https://www.qobuz.com/us-en/label/some-label/page/2", link.Link{Kind: link.Label, ID: "some-label"}},
		// An artist whose slug is "page" is not a page number.
		{"https://www.qobuz.com/it-it/interpreter/page/123456", link.Link{Kind: link.Artist, ID: "123456"}},
		{"https://www.qobuz.com/fr-fr/playlists/some-playlist/3000001", link.Link{Kind: link.Playlist, ID: "3000001"}},
		{"https://www.qobuz.com/fr-fr/playlists/3000001", link.Link{Kind: link.Playlist, ID: "3000001"}},
		// Nor is a playlist whose slug is.
		{"https://www.qobuz.com/us-en/playlists/page/3000001/page/2", link.Link{Kind: link.Playlist, ID: "3000001"}},
		{"playlist:rock", link.Link{Kind: link.Playlist, ID: "rock"}},
		{"album:abcdefghijklm", link.Link{Kind: link.Album, ID: "abcdefghijklm"}},
		{"track:200000001", link.Link{Kind: link.Track, ID: "200000001"}},
	} {
		got, err := link.Parse(tc.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseRefusesWhatItCannotUse(t *testing.T) {
	for _, in := range []string{
		"",
		"https://www.qobuz.com/it-it/",
		"https://www.qobuz.com/it-it/album",
		"https://www.qobuz.com/it-it/magazine/some-article/123",
		"genre:rock",
		"https://www.qobuz.com/us-en/playlists/page/2",
		"https://www.qobuz.com/us-en/playlists/rock",
		"https://www.qobuz.com/us-en/playlists/rock/page/2",
		"https://open.qobuz.com/playlist/3000001x",
		"https://open.spotify.com/album/abc",
	} {
		if _, err := link.Parse(in); err == nil {
			t.Errorf("Parse(%q) should have failed", in)
		}
	}
}
