package qobuz_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davidetoniatti/qoget/internal/qobuz"
)

// A machine that reaches the outside only through a proxy has to download through it too, and
// not just sign in and search.
//
// net/http reads the proxy variables once per process and never proxies localhost, so the
// client runs in a process of its own and asks for a host that only the proxy can answer for.
func TestDownloadGoesThroughTheProxyOfTheEnvironment(t *testing.T) {
	const target = "QOGET_TEST_PROXIED_DOWNLOAD"
	if path := os.Getenv(target); path != "" {
		file := &qobuz.File{URL: "http://stream.invalid/10000001.flac"}
		if _, err := qobuz.New(qobuz.Options{}).Download(context.Background(), file, path, nil); err != nil {
			t.Fatalf("Download: %v", err)
		}
		return
	}

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("proxied " + r.URL.String()))
	}))
	t.Cleanup(proxy.Close)

	path := filepath.Join(t.TempDir(), "01 - First Song.flac")
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "REQUEST_METHOD":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "HTTP_PROXY="+proxy.URL, target+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("download behind a proxy: %v\n%s", err, out)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "proxied http://stream.invalid/10000001.flac"; string(body) != want {
		t.Errorf("download = %q, want %q", body, want)
	}
}
