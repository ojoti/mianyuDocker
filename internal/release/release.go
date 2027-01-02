// Package release checks the stable GitHub channel without sending local
// credentials, request parameters or settings to GitHub.
package release

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const Current = "2.0.0-rc.2"
const latestURL = "https://api.github.com/repos/ojoti/mianyuDocker/releases/latest"

type Info struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	URL       string `json:"url"`
}

// Older releases used v1.4 instead of v1.4.0. Accept them for display only.
var stableTag = regexp.MustCompile(`^v(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})(?:\.(0|[1-9][0-9]{0,5}))?$`)

func newer(candidate, installed string) bool {
	base, _, pre := strings.Cut(installed, "-")
	a, b := stableTag.FindStringSubmatch("v"+candidate), stableTag.FindStringSubmatch("v"+base)
	if a == nil || b == nil || a[3] == "" {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return pre
}

func Check(ctx context.Context) (Info, error) {
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return check(ctx, client, latestURL)
}

func check(ctx context.Context, client *http.Client, endpoint string) (Info, error) {
	result := Info{Current: Current}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mianyuDocker-update-check")
	res, err := client.Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	var meta struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&meta) != nil ||
		meta.Draft || meta.Prerelease || !stableTag.MatchString(meta.Tag) {
		return result, errors.New("unable to verify GitHub stable release")
	}
	result.Latest = strings.TrimPrefix(meta.Tag, "v")
	result.Available = newer(result.Latest, Current)
	result.URL = "https://github.com/ojoti/mianyuDocker/releases/tag/" + meta.Tag
	return result, nil
}
