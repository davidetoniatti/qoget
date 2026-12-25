package qobuz

import (
	"context"
	"errors"
	"fmt"
	"time"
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
	attempts, wait := c.attempts, c.retryWait

	var err error
	formatFails := true
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return nil, errors.Join(err, ctx.Err())
			case <-time.After(wait):
			}
			wait *= 2
		}

		var file *File
		if file, err = c.FileURL(ctx, trackID, format); err == nil {
			err = c.Download(ctx, file.URL, path, progress)
		}
		if err == nil {
			return file, nil
		}
		if ctx.Err() != nil || !worthRepeating(err) {
			return nil, err
		}
		formatFails = formatFails && isAPIServerError(err)
	}
	err = fmt.Errorf("gave up after %d attempts: %w", attempts, err)

	formats := format.fallbacks()
	if c.noFallback || !formatFails || len(formats) == 1 {
		return nil, err
	}
	file, lowerErr := c.Fetch(ctx, trackID, formats[1], path, progress)
	if lowerErr != nil {
		return nil, fmt.Errorf("%w; then %s: %w", err, formats[1], lowerErr)
	}
	return file, nil
}
