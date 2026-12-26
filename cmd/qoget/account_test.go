package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/davidetoniatti/qoget/internal/config"
)

// The environment overrides the settings for one run; what the file says must survive it.
func TestSavingLeavesTheEnvironmentOut(t *testing.T) {
	stubQobuz(t, `{"id":1,"email":"user@example.com"}`)
	for name, tc := range map[string]struct {
		command func(*environment) error
		want    map[string]any
	}{
		"config set": {
			func(env *environment) error { return env.configure([]string{"set", "limit", "5"}) },
			map[string]any{"auth_token": "FILETOKEN", "quality": "flac-16", "directory": "~/music", "folder_format": "", "limit": 5.0},
		},
		"config reset": {
			func(env *environment) error { return env.configure([]string{"reset"}) },
			map[string]any{"auth_token": "FILETOKEN", "quality": "flac-24-192"},
		},
		"login": {
			func(env *environment) error { return env.login(context.Background(), []string{"-token", "NEWTOKEN"}) },
			map[string]any{"auth_token": "NEWTOKEN", "quality": "flac-16", "directory": "~/music", "folder_format": ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, out := testEnvironment(t, strings.NewReader(""))
			file := `{"auth_token":"FILETOKEN","quality":"flac-16","directory":"~/music","folder_format":""}`
			if err := os.WriteFile(env.configPath, []byte(file), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("QOGET_AUTH_TOKEN", "ENVTOKEN")
			t.Setenv("QOGET_QUALITY", "mp3-320")
			t.Setenv("QOGET_DIRECTORY", "/env/R&B")
			if err := tc.command(env); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(env.configPath)
			if err != nil {
				t.Fatal(err)
			}
			var saved map[string]any
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			for key, want := range tc.want {
				if saved[key] != want {
					t.Errorf("%s = %v in the file, want %v", key, saved[key], want)
				}
			}

			out.Reset()
			if err := env.configure([]string{"show"}); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`"quality": "mp3-320"`, `"directory": "/env/R&B"`, `"auth_token": "<set, 8 characters>"`} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("config show lacks %s, which the environment sets:\n%s", want, out)
				}
			}
		})
	}
}

// A token that is only in the environment is not in the file, so none is kept.
func TestConfigResetSaysWhetherATokenWasKept(t *testing.T) {
	for token, want := range map[string]bool{"FILETOKEN": true, "": false} {
		env, out := testEnvironment(t, strings.NewReader(""))
		t.Setenv("QOGET_AUTH_TOKEN", "ENVTOKEN")
		cfg := config.Default()
		cfg.AuthToken = token
		if err := config.Save(env.configPath, cfg); err != nil {
			t.Fatal(err)
		}
		if err := env.configure([]string{"reset"}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "token kept"); got != want {
			t.Errorf("with the token %q in the file, reset says %q", token, out)
		}
	}
}

// A file that is not JSON must not stand in the way of the commands that repair it, and
// what it held, maybe the token, is kept, beside any backup already there.
func TestConfigRepairsABrokenFile(t *testing.T) {
	env, out := testEnvironment(t, strings.NewReader(""))
	broken := `{"auth_token":"FILETOKEN",`
	if err := os.WriteFile(env.configPath, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	earlier := env.configPath + ".bak"
	if err := os.WriteFile(earlier, []byte("a good copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.configure([]string{"path"}); err != nil || out.String() != env.configPath+"\n" {
		t.Errorf("config path: %q, %v", out, err)
	}

	out.Reset()
	if err := env.configure([]string{"reset"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(earlier); err != nil || string(data) != "a good copy" {
		t.Errorf("the backup that was there now holds %q, %v", data, err)
	}
	backup := earlier + ".2"
	if data, err := os.ReadFile(backup); err != nil || string(data) != broken {
		t.Errorf("the broken file was not kept: %q, %v", data, err)
	}
	if info, err := os.Stat(backup); err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode of the kept file = %o, want 600", info.Mode().Perm())
	}
	if !strings.Contains(out.String(), backup+"\n") || strings.Contains(out.String(), "token kept") {
		t.Errorf("reset does not say where the broken file went: %q", out)
	}
	if cfg, err := config.LoadFile(env.configPath); err != nil || *cfg != *config.Default() {
		t.Errorf("settings after reset = %+v, %v, want the defaults", cfg, err)
	}

	// What cannot be read at all cannot be kept either, so it is left alone.
	env.configPath = t.TempDir()
	if err := env.configure([]string{"reset"}); err == nil {
		t.Error("reset replaced something that is not a file")
	}
}

// A token copied out of the JSON response may bring its quotes and some space along.
func TestLoginStripsQuotesAndSpace(t *testing.T) {
	requests := stubQobuz(t, `{"id":1}`)
	for _, token := range []string{`"tok"`, `"tok" `, ` "tok"`, "\" tok \"\r\n"} {
		env, _ := testEnvironment(t, strings.NewReader(""))
		*requests = nil
		if err := env.login(context.Background(), []string{"-token", token}); err != nil {
			t.Fatal(err)
		}
		if sent := (*requests)[0].Header.Get("X-User-Auth-Token"); sent != "tok" {
			t.Errorf("-token %q sent %q, want tok", token, sent)
		}
	}
}

// Only Qobuz can refuse a token; not reaching it says nothing about the one given.
func TestLoginFailsWithoutBlamingTheToken(t *testing.T) {
	// The waits between attempts pass on a fake clock.
	synctest.Test(t, func(t *testing.T) {
		env, _ := testEnvironment(t, strings.NewReader(""))
		err := env.login(context.Background(), []string{"-token", "NEWTOKEN"})
		if err == nil || strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "no network") {
			t.Errorf("err = %v, want the network blamed", err)
		}
	})
}

// main prints the error a command returns, so the command itself prints only the usage.
func TestFlagErrorsAreLeftToMain(t *testing.T) {
	for name, command := range map[string]func(*environment, []string) error{
		"login":   func(env *environment, args []string) error { return env.login(context.Background(), args) },
		"history": (*environment).history,
	} {
		for _, arg := range []string{"-nonsense", "-h"} {
			env, out := testEnvironment(t, strings.NewReader(""))
			err := command(env, []string{arg})
			if arg == "-h" && !errors.Is(err, flag.ErrHelp) || arg != "-h" && (err == nil || !strings.Contains(err.Error(), arg)) {
				t.Errorf("%s %s: err = %v", name, arg, err)
			}
			if strings.Contains(out.String(), "nonsense") || strings.Count(out.String(), "Usage:") != 1 {
				t.Errorf("%s %s printed more than the usage, once:\n%s", name, arg, out)
			}
		}
	}
}

// Without a token Qobuz refuses everything, so the user is told to sign in before it is asked.
func TestCommandsNeedAToken(t *testing.T) {
	requests := stubQobuz(t, `{}`)
	for name, command := range map[string]func(*environment, context.Context, []string) error{
		"dl":     (*environment).download,
		"search": (*environment).search,
		"lucky":  (*environment).lucky,
		"info":   (*environment).info,
	} {
		env, _ := testEnvironment(t, strings.NewReader(""))
		if err := config.Save(env.configPath, config.Default()); err != nil {
			t.Fatal(err)
		}
		if err := command(env, context.Background(), []string{"track:1"}); err == nil || !strings.Contains(err.Error(), "qoget login") {
			t.Errorf("%s: err = %v, want to be told to sign in", name, err)
		}
	}
	if len(*requests) != 0 {
		t.Errorf("%d requests without a token, want none", len(*requests))
	}
}
