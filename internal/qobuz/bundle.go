package qobuz

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// The web player publishes the app id and the pieces of the signing secrets in its own
// JavaScript bundle. Qobuz rotates both, so they are read from the bundle on first use
// rather than configured.
var (
	bundlePattern     = regexp.MustCompile(`(?i)<script src="(/resources/[^"]+bundle\.js)"></script>`)
	appIDPattern      = regexp.MustCompile(`production:\{api:\{appId:"(\d{9})",appSecret:"\w{32}"`)
	seedPattern       = regexp.MustCompile(`(?i)[a-z]\.initialSeed\("([\w=]+)",window\.utimezone\.([a-z]+)\)`)
	infoExtrasPattern = regexp.MustCompile(`(?i)name:"\w+/([a-z]+)",info:"([\w=]+)",extras:"([\w=]+)"`)
)

// secretTailLength is how much of each assembled secret is padding the player appends.
// Dropping it is what leaves valid base64 behind.
const secretTailLength = 44

// bundle is what the player publishes: the app id every request needs, and the secrets a
// stream URL is signed with.
type bundle struct {
	appID   string
	secrets []string
}

// fetchBundle reads the app id and the signing secrets out of the web player.
//
// Each secret is assembled from three fragments the bundle keeps apart, one set per
// timezone. Which set signs successfully depends on the account, so all of them are kept
// and tried in turn; the first two are swapped because the player itself prefers the
// second.
func fetchBundle(ctx context.Context, client *http.Client, playURL string) (*bundle, error) {
	login, err := getText(ctx, client, playURL+"/login")
	if err != nil {
		return nil, err
	}

	path := bundlePattern.FindStringSubmatch(login)
	if len(path) < 2 {
		return nil, fmt.Errorf("qobuz: no player bundle in %s/login", playURL)
	}

	js, err := getText(ctx, client, playURL+path[1])
	if err != nil {
		return nil, err
	}

	appID := appIDPattern.FindStringSubmatch(js)
	if len(appID) < 2 {
		return nil, fmt.Errorf("qobuz: no app id in player bundle %s", path[1])
	}

	secrets, err := extractSecrets(js)
	if err != nil {
		return nil, err
	}
	return &bundle{appID: appID[1], secrets: secrets}, nil
}

// fragments are the three parts of one timezone's secret, in the order they concatenate.
type fragments struct {
	timezone string
	seed     string
	info     string
	extras   string
}

func extractSecrets(js string) ([]string, error) {
	var (
		sets  []fragments
		known = map[string]int{}
	)
	for _, m := range seedPattern.FindAllStringSubmatch(js, -1) {
		timezone := strings.ToLower(m[2])
		if at, seen := known[timezone]; seen {
			sets[at].seed += m[1]
			continue
		}
		known[timezone] = len(sets)
		sets = append(sets, fragments{timezone: timezone, seed: m[1]})
	}
	if len(sets) == 0 {
		return nil, fmt.Errorf("qobuz: no secret seeds in player bundle")
	}
	if len(sets) > 1 {
		sets[0], sets[1] = sets[1], sets[0]
	}

	for _, m := range infoExtrasPattern.FindAllStringSubmatch(js, -1) {
		// The swap above invalidated the positions in known, so match on the timezone.
		timezone := strings.ToLower(m[1])
		for i := range sets {
			if sets[i].timezone == timezone {
				sets[i].info, sets[i].extras = m[2], m[3]
				break
			}
		}
	}

	var secrets []string
	for _, set := range sets {
		assembled := set.seed + set.info + set.extras
		if len(assembled) <= secretTailLength {
			continue
		}
		decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(assembled[:len(assembled)-secretTailLength], "="))
		if err != nil {
			// One unusable timezone is normal; another one usually signs.
			continue
		}
		secrets = append(secrets, string(decoded))
	}
	if len(secrets) == 0 {
		return nil, fmt.Errorf("qobuz: no usable secret in player bundle")
	}
	return secrets, nil
}

func getText(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("qobuz: build request: %w", err)
	}
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("qobuz: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", &statusError{path: url, code: resp.StatusCode, message: http.StatusText(resp.StatusCode)}
	}

	// The bundle is several megabytes; the limit is there to stop a redirect to something
	// unbounded, not to bound the bundle itself.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", fmt.Errorf("qobuz: %s: read response: %w", url, err)
	}
	return string(body), nil
}
