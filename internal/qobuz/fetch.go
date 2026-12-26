package qobuz

import (
	"context"
	"fmt"
)

// Fetch resolves a stream URL for one track and writes the file, making another attempt
// where the failure was the kind another attempt can fix. It returns what was delivered.
//
// The URL is resolved again on every attempt rather than reused: it is signed with a
// timestamp, and one that has sat through a backoff is the likelier of the two to have gone
// stale.
//
// A server error on every one of the attempts to resolve it may be about the format, so the
// next one down is then fetched the same way, unless NoFallback is set. The single attempt left
// by an earlier failure does not count as all of them: it says too little about the format.
func (c *Client) Fetch(ctx context.Context, trackID string, format Format, path string, progress Progress) (*File, error) {
	// Read apart from the file, so that a player that is down is not taken for a format that is.
	// One that is known already is no sign that the service works.
	if !c.hasBundle() {
		if err := c.retry(ctx, &c.serviceDown, func() error { return c.ensureBundle(ctx) }); err != nil {
			return nil, err
		}
	}

	var file *File
	serverErrors := 0
	err := c.retry(ctx, &c.serviceDown, func() (err error) {
		if file, err = c.FileURL(ctx, trackID, format); err == nil {
			err = c.Download(ctx, file.URL, path, progress)
		}
		if isAPIServerError(err) {
			serverErrors++
		}
		return err
	})
	if err == nil {
		return file, nil
	}

	formats := format.fallbacks()
	if ctx.Err() != nil || c.noFallback || serverErrors < c.attempts || len(formats) == 1 {
		return nil, err
	}
	// Still the same track, so the next format gets all of its attempts too.
	c.serviceDown = false
	file, lowerErr := c.Fetch(ctx, trackID, formats[1], path, progress)
	if lowerErr != nil {
		return nil, fmt.Errorf("%w; then %s: %w", err, formats[1], lowerErr)
	}
	return file, nil
}
