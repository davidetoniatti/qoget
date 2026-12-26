package qobuz

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"time"
)

// retry calls try until it succeeds, fails in a way another attempt cannot fix, or has had
// its attempts. It stops as soon as the caller's context ends, in the wait too.
//
// down belongs to the host being asked. It is set once every attempt has failed in passing, and
// leaves the calls after that a single attempt each until one succeeds: otherwise the waits of
// a long discography would add up to hours while the host is down.
func (c *Client) retry(ctx context.Context, down *bool, try func() error) error {
	attempts, wait := c.attempts, c.retryWait
	if *down {
		attempts = 1
	}
	for attempt := 1; ; attempt++ {
		err := try()
		if err == nil {
			*down = false
			return nil
		}
		if ctx.Err() != nil || !worthRepeating(err) {
			return err
		}
		if attempt >= attempts {
			*down = true
			if attempt == 1 {
				return err
			}
			return fmt.Errorf("gave up after %d attempts: %w", attempt, err)
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// statusError is an HTTP status this package could not use, kept typed so that a server
// having a bad minute can be told from one that has given an answer.
type statusError struct {
	// path is the API call, the player page or the image, and empty for a stream: its address
	// is signed and expires, and it has no message body worth quoting.
	path    string
	code    int
	message string
}

func (e *statusError) Error() string {
	if e.path == "" {
		return fmt.Sprintf("qobuz: stream returned %d", e.code)
	}
	return fmt.Sprintf("qobuz: %s returned %d: %s", e.path, e.code, e.message)
}

// isAPIServerError reports whether an API call, rather than a stream, was answered with a 5xx.
func isAPIServerError(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.path != "" && status.code >= http.StatusInternalServerError
}

// worthRepeating reports whether a failed attempt is worth making again.
//
// Stated by what may not be repeated: an answer Qobuz has given and a failure writing the
// file. Everything left is the network or a server having a bad minute, which is precisely
// what another attempt is for, and what an unrepeatable failure costs by being retried is two
// more attempts against a local error.
//
// A caller that has stopped asking cannot be told from here: a request that ran out of its
// own time reports the same context.DeadlineExceeded. Only the caller's context knows.
func worthRepeating(err error) bool {
	switch {
	case errors.Is(err, ErrUnavailable), errors.Is(err, ErrWrongContainer), errors.Is(err, ErrLowerQuality):
		return false
	case errors.As(err, new(*fs.PathError)), errors.As(err, new(*os.LinkError)):
		// The disk, not the network: the same write fails the same way.
		return false
	}

	var status *statusError
	if errors.As(err, &status) {
		return status.code == http.StatusRequestTimeout ||
			status.code == http.StatusTooManyRequests ||
			// A stream URL that has expired; the next attempt asks for another.
			(status.path == "" && status.code == http.StatusForbidden) ||
			status.code >= http.StatusInternalServerError
	}
	return true
}
