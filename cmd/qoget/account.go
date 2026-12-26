package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/davidetoniatti/qoget/internal/config"
	"github.com/davidetoniatti/qoget/internal/history"
	"github.com/davidetoniatti/qoget/internal/naming"
	"github.com/davidetoniatti/qoget/internal/qobuz"
)

const loginHelp = `Usage: qoget login [-token TOKEN]

Stores the account token and checks it against Qobuz. Without -token, the token is asked
for on the terminal (it is not echoed).

The token is copied from a browser session:

  1. Log in at https://play.qobuz.com in Chrome or Firefox.
  2. Open the developer tools (F12 or Cmd-Opt-I), Network tab, and filter on "user/login".
  3. Reload https://play.qobuz.com/login and click the "login" request that appears.
  4. In its Response, copy the value of "user_auth_token".

The token is a JWT and expires; when downloads start failing with 401, repeat these steps.
`

// login is "qoget login": store the token and check it with user/get.
func (env *environment) login(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // main prints the error
	fs.Usage = func() { fmt.Fprint(env.stderr, loginHelp) }
	var token string
	fs.StringVar(&token, "token", "", "the account's user_auth_token (asked for if missing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.configErr != nil {
		return env.configErr
	}
	cfg, err := config.LoadFile(env.configPath)
	if err != nil {
		return err
	}

	if token == "" {
		fmt.Fprint(env.stdout, "Paste the user_auth_token (see \"qoget login -h\" for where to find it): ")
		token, err = env.readSecret(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(env.stdout)
	}
	token = strings.Trim(token, "\" \t\r\n")
	if token == "" {
		return errors.New("no token given")
	}

	client := qobuz.New(qobuz.Options{AuthToken: token})
	user, err := client.User(ctx)
	if err != nil {
		return fmt.Errorf("could not check the token: %w", err)
	}
	cfg.AuthToken = token
	if err := config.Save(env.configPath, cfg); err != nil {
		return err
	}
	fmt.Fprintf(env.stdout, "logged in as %s (%s, user id %s)\n", cmp.Or(user.DisplayName, user.Email), user.Email, user.ID)
	if user.Offer != "" {
		state := "active"
		if user.Canceled {
			state = "not renewing"
		}
		fmt.Fprintf(env.stdout, "plan: %s until %s (%s); %s\n", user.Offer, user.EndDate, state, user.Credential)
	}
	fmt.Fprintf(env.stdout, "token saved to %s\n", env.configPath)
	return nil
}

// readSecret reads one line without echo when stdin is a terminal, and plainly otherwise so
// a token can be piped in.
func (env *environment) readSecret(ctx context.Context) (string, error) {
	f, ok := env.stdin.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return env.readLine(ctx)
	}
	fd := int(f.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	token, err := env.await(ctx, func() (string, error) {
		data, err := term.ReadPassword(fd)
		return string(data), err
	})
	if ctx.Err() != nil {
		// ReadPassword is still waiting, with the echo off, or is about to turn it off: a
		// Restore before that would be undone.
		awaitChange(fd, state)
		_ = term.Restore(fd, state)
	}
	return token, err
}

// awaitChange waits for the terminal to leave state. It gives up soon, since no change comes
// if the read never started or is already over, or if the echo was off to begin with.
func awaitChange(fd int, state *term.State) {
	for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if now, err := term.GetState(fd); err != nil || *now != *state {
			return
		}
	}
}

// readLine reads one line; the last one may lack its newline.
func (env *environment) readLine(ctx context.Context) (string, error) {
	return env.await(ctx, func() (string, error) {
		line, err := bufio.NewReader(env.stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimSpace(line), nil
	})
}

// await runs a read that knows nothing of ctx and gives up on it when ctx ends. The read
// itself cannot be cancelled: it stays behind until the process exits, so an interrupted
// command must not read stdin again. It is not started if ctx has ended already.
func (env *environment) await(ctx context.Context, read func() (string, error)) (string, error) {
	type answer struct {
		text string
		err  error
	}
	answers := make(chan answer, 1)
	if ctx.Err() == nil {
		go func() {
			text, err := read()
			answers <- answer{text, err}
		}()
	}
	var got answer
	select {
	case got = <-answers:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		// The cursor is still on the prompt's line.
		fmt.Fprintln(env.stdout)
		return "", context.Cause(ctx)
	}
	return got.text, got.err
}

const configHelp = `Usage: qoget config <show|path|set KEY VALUE|reset>

  show             print the settings (token hidden)
  path             print where the settings file is
  set KEY VALUE    change one setting
  reset            write the defaults, keeping the token (a broken file is kept as .bak, .bak.2, ...)

Keys: %s

Templates may use: %s
`

// configure is "qoget config".
func (env *environment) configure(args []string) error {
	help := fmt.Sprintf(configHelp, strings.Join(config.Keys(), ", "), strings.Join(naming.Names(), ", "))
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(env.stdout, help)
		return nil
	}
	switch args[0] {
	case "show", "path", "set", "reset":
	default:
		fmt.Fprint(env.stderr, help)
		return fmt.Errorf("unknown config command %q", args[0])
	}
	if env.configErr != nil {
		return env.configErr
	}
	if args[0] == "path" {
		fmt.Fprintln(env.stdout, env.configPath)
		return nil
	}
	load := config.LoadFile
	if args[0] == "show" {
		load = config.Load
	}
	cfg, err := load(env.configPath)
	var unread *os.PathError
	if err != nil && args[0] == "reset" && !errors.As(err, &unread) {
		// The file was read but makes no sense: the token in it, if any, is for the user to recover.
		backup, backupErr := config.BackUp(env.configPath)
		if backupErr != nil {
			return backupErr
		}
		fmt.Fprintf(env.stdout, "%v\nthe broken file, with any token it holds, is kept as %s\n", err, backup)
		cfg, err = config.Default(), nil
	}
	if err != nil {
		return err
	}
	switch args[0] {
	case "show":
		out := json.NewEncoder(env.stdout)
		out.SetEscapeHTML(false)
		out.SetIndent("", "  ")
		if err := out.Encode(cfg.Redacted()); err != nil {
			return err
		}
		fmt.Fprintf(env.stdout, "\n%s\n", env.configPath)
		return nil
	case "set":
		if len(args) != 3 {
			fmt.Fprint(env.stderr, help)
			return errors.New("config set takes a key and a value")
		}
		if err := cfg.Set(args[1], args[2]); err != nil {
			return err
		}
		if err := config.Save(env.configPath, cfg); err != nil {
			return err
		}
		fmt.Fprintf(env.stdout, "%s set\n", strings.ToLower(args[1]))
		return nil
	default: // reset
		fresh := config.Default()
		fresh.AuthToken = cfg.AuthToken
		if err := config.Save(env.configPath, fresh); err != nil {
			return err
		}
		kept := ""
		if fresh.AuthToken != "" {
			kept = " (token kept)"
		}
		fmt.Fprintf(env.stdout, "defaults written to %s%s\n", env.configPath, kept)
		return nil
	}
}

// history is "qoget history": what has been downloaded, or forget it all.
func (env *environment) history(args []string) error {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // main prints the error
	fs.Usage = func() {
		fmt.Fprintln(env.stderr, "Usage: qoget history [-purge]\n\nLists what has been downloaded (kind:id per line); -purge forgets it all.")
	}
	var purge bool
	fs.BoolVar(&purge, "purge", false, "delete the history, so everything may be downloaded again")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := config.HistoryPath()
	if err != nil {
		return err
	}
	if purge {
		if err := history.Purge(path); err != nil {
			return err
		}
		fmt.Fprintf(env.stdout, "history purged (%s)\n", path)
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(env.stdout, "nothing downloaded yet (%s)\n", path)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprint(env.stdout, string(data))
	return nil
}
