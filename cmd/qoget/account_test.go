package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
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
			file := `{"auth_token":"FILETOKEN","app_id":"123456789","secrets":["secret"],"quality":"flac-16","directory":"~/music","folder_format":""}`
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
