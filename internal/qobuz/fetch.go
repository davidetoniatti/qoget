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
// next one down is then fetched the same way, unless NoFallback is set.
func (c *Client) Fetch(ctx context.Context, trackID string, format Format, path string, progress Progress) (*File, error) {
	// Read apart from the file, so that a player that is down is not taken for a format that is.
	if err := c.retry(ctx, func() error { return c.ensureBundle(ctx) }); err != nil {
		return nil, err
	}

	var file *File
	formatFails := true
	err := c.retry(ctx, func() (err error) {
		if file, err = c.FileURL(ctx, trackID, format); err == nil {
			err = c.Download(ctx, file.URL, path, progress)
		}
		formatFails = formatFails && isAPIServerError(err)
		return err
	})
	if err == nil {
		return file, nil
	}

	formats := format.fallbacks()
	if ctx.Err() != nil || c.noFallback || !formatFails || len(formats) == 1 {
		return nil, err
	}
	file, lowerErr := c.Fetch(ctx, trackID, formats[1], path, progress)
	if lowerErr != nil {
		return nil, fmt.Errorf("%w; then %s: %w", err, formats[1], lowerErr)
	}
	return file, nil
}
