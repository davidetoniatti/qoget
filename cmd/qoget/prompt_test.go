package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/davidetoniatti/qoget/internal/config"
	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
)

// testEnvironment runs commands against a settings file of its own, with nothing coming
// from the caller's environment or home.
func testEnvironment(t *testing.T, stdin io.Reader) (*environment, *strings.Builder) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	for _, name := range []string{"QOGET_AUTH_TOKEN", "QOGET_QUALITY", "QOGET_DIRECTORY"} {
		t.Setenv(name, "")
	}
	cfg := config.Default()
	cfg.AuthToken, cfg.Directory = "FILETOKEN", dir
	path := filepath.Join(dir, "config.json")
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	return &environment{stdin: stdin, stdout: &out, stderr: &out, configPath: path}, &out
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stubQobuz answers every API call with body, keeping the test off the network, and
// returns the calls made so far. Reading the web player, which comes before the first call,
// is not one of them.
func stubQobuz(t *testing.T, body string) *[]*http.Request {
	t.Helper()
	var requests []*http.Request
	real := http.DefaultTransport
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		answer := body
		switch {
		case r.URL.Path == "/login":
			answer = `<script src="/resources/8.2.0/bundle.js"></script>`
		case strings.HasSuffix(r.URL.Path, "/bundle.js"):
			answer = qobuztest.PlayerBundle("123456789", "secret")
		default:
			requests = append(requests, r)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = real })
	return &requests
}

var errInterrupted = errors.New("interrupt signal received")

// blockedInput is a user who never answers: the first read interrupts the command instead.
type blockedInput struct {
	interrupt context.CancelCauseFunc
	forever   chan struct{}
}

func (b *blockedInput) Read([]byte) (int, error) {
	b.interrupt(errInterrupted)
	<-b.forever
	return 0, io.EOF
}

func TestInterruptEndsThePrompts(t *testing.T) {
	stubQobuz(t, `{"albums":{"items":[{"id":"a1","title":"Some Album"}]}}`)
	for name, command := range map[string]func(*environment, context.Context) error{
		"login":  func(env *environment, ctx context.Context) error { return env.login(ctx, nil) },
		"search": func(env *environment, ctx context.Context) error { return env.search(ctx, []string{"some album"}) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			input := &blockedInput{interrupt: cancel, forever: make(chan struct{})}
			t.Cleanup(func() { close(input.forever) })
			env, _ := testEnvironment(t, input)

			done := make(chan error, 1)
			go func() { done <- command(env, ctx) }()
			select {
			case err := <-done:
				if !errors.Is(err, errInterrupted) {
					t.Errorf("err = %v, want the interruption", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting for an answer after the interrupt")
			}
		})
	}
}
