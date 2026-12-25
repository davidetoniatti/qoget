package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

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
			t.Setenv("QOGET_DIRECTORY", "/env")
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
			if !strings.Contains(out.String(), `"quality": "mp3-320"`) || !strings.Contains(out.String(), `"directory": "/env"`) {
				t.Errorf("config show hides what the environment sets:\n%s", out)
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
