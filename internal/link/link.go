// Package link reads Qobuz URLs: which kind of thing they name and its id.
package link

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// Kind is what a Qobuz URL points at.
type Kind string

const (
	Album    Kind = "album"
	Track    Kind = "track"
	Artist   Kind = "artist"
	Label    Kind = "label"
	Playlist Kind = "playlist"
)

// Link is a parsed Qobuz URL.
type Link struct {
	Kind Kind
	ID   string
}

// Parse reads a Qobuz URL of any of the forms the store, the web player and the share
// buttons produce:
//
//	https://www.qobuz.com/it-it/album/<slug>/<id>
//	https://www.qobuz.com/it-it/interpreter/<slug>/<id>     (an artist)
//	https://www.qobuz.com/it-it/label/<slug>/<id>
//	https://www.qobuz.com/us-en/track/<id>
//	https://open.qobuz.com/album/<id>   https://play.qobuz.com/album/<id>
//	https://open.qobuz.com/artist/<id>  https://open.qobuz.com/playlist/<id>
//	https://www.qobuz.com/fr-fr/playlists/<slug>/<id>
//	https://www.qobuz.com/playlist/<id>
//
// A bare "<kind>:<id>" (album:abcdefghijklm, track:200000001) is accepted too, for things
// already known by id.
func Parse(raw string) (Link, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Link{}, errors.New("link: empty")
	}

	if kind, id, ok := strings.Cut(raw, ":"); ok && !strings.Contains(kind, "/") && !strings.HasPrefix(id, "//") {
		return withID(raw, Kind(strings.ToLower(kind)), id)
	}

	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Link{}, fmt.Errorf("link: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	if host != "qobuz.com" && !strings.HasSuffix(host, ".qobuz.com") {
		return Link{}, fmt.Errorf("link: not a Qobuz URL: %s", u.Hostname())
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	// The store puts a locale first (it-it, us-en); the player and open.qobuz.com do not.
	if isLocale(parts[0]) {
		parts = parts[1:]
	}
	if len(parts) < 2 {
		return Link{}, fmt.Errorf("link: %s names nothing to download", raw)
	}

	kind := Kind(parts[0])
	switch kind {
	case "interpreter":
		kind = Artist
	case "playlists":
		kind = Playlist
	}

	// The store appends /page/N to long listings. With fewer than four parts "page" is the
	// slug and the number after it the id, except under playlists, which have a listing of
	// their own.
	if n := len(parts); n >= 4 && parts[n-2] == "page" {
		parts = parts[:n-2]
	} else if n == 3 && kind == Playlist && parts[1] == "page" {
		return Link{}, fmt.Errorf("link: %s names nothing to download", raw)
	}

	// The id is the last segment; the store puts a slug before it, the player does not.
	return withID(raw, kind, parts[len(parts)-1])
}

func withID(raw string, kind Kind, id string) (Link, error) {
	switch kind {
	case Album, Track, Artist, Label, Playlist:
	default:
		return Link{}, fmt.Errorf("link: %s is not an album, track, artist, label or playlist", raw)
	}
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, "/?&# ") {
		return Link{}, fmt.Errorf("link: %q is not an id", id)
	}
	// Only album ids have letters. Elsewhere what stands in the id's place is a slug: the store
	// has artist pages and playlist listings without an id (/playlists/rock).
	if kind != Album && strings.Trim(id, "0123456789") != "" {
		return Link{}, fmt.Errorf("link: %s holds no id: %q is not a number", raw, id)
	}
	return Link{Kind: kind, ID: id}, nil
}

// isLocale recognises the store's language-country prefix ("it-it", "us-en", "fr-fr").
func isLocale(s string) bool {
	ok, _ := path.Match("[a-z][a-z]-[a-z][a-z]", s)
	return ok
}
