package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type github struct {
	base, web string
}

const upstream = "gitleaks/gitleaks"

// tagShape is a gitleaks release tag; a tag read from the API is checked
// against it before it reaches a URL or a file name.
var tagShape = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

var commitShape = regexp.MustCompile(`^[0-9a-f]{40}$`)

type release struct {
	Published  time.Time `json:"published_at"`
	Tag        string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
}

// perPage and maxPages bound the release listing: gitleaks listed 190
// releases at v8.30.1.
const (
	perPage  = 100
	maxPages = 10
)

// releases returns gitleaks' releases that are neither drafts nor
// pre-releases, newest first.
func (g github) releases(ctx context.Context) ([]release, error) {
	var out []release
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("%s lists more than %d releases", upstream, perPage*maxPages)
		}
		var rs []release
		path := fmt.Sprintf("/repos/%s/releases?per_page=%d&page=%d", upstream, perPage, page)
		if err := g.getJSON(ctx, path, &rs); err != nil {
			return nil, err
		}
		for _, r := range rs {
			if !r.Draft && !r.Prerelease && tagShape.MatchString(r.Tag) {
				out = append(out, r)
			}
		}
		if len(rs) < perPage {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s lists no release", upstream)
	}
	slices.SortStableFunc(out, func(a, b release) int { return b.Published.Compare(a.Published) })
	return out, nil
}

// ciPinLine is the gitleaks pin in cplieger/ci's ci.yaml, the line under
// its Renovate comment.
var ciPinLine = regexp.MustCompile(`depName=gitleaks/gitleaks\s*\n\s*VERSION=(v\d+\.\d+\.\d+)\s*\n`)

func (g github) ciPin(ctx context.Context) (string, error) {
	b, err := g.get(ctx, g.base+"/repos/cplieger/ci/contents/.github/workflows/ci.yaml", "application/vnd.github.raw+json", 1<<20)
	if err != nil {
		return "", err
	}
	return parseCIPin(b)
}

func parseCIPin(ciYAML []byte) (string, error) {
	m := ciPinLine.FindSubmatch(ciYAML)
	if m == nil {
		return "", errors.New("cplieger/ci's ci.yaml names no gitleaks VERSION under its Renovate comment")
	}
	return string(m[1]), nil
}

func (g github) tagCommit(ctx context.Context, tag string) (string, error) {
	b, err := g.get(ctx, g.base+"/repos/"+upstream+"/commits/"+tag, "application/vnd.github.sha", 1<<10)
	if err != nil {
		return "", err
	}
	if c := strings.TrimSpace(string(b)); commitShape.MatchString(c) {
		return c, nil
	}
	return "", fmt.Errorf("%s %s resolves to no commit id", upstream, tag)
}

// config returns config/gitleaks.toml at commit; v8.30.1's is 104 KB.
func (g github) config(ctx context.Context, commit string) ([]byte, error) {
	return g.get(ctx, g.base+"/repos/"+upstream+"/contents/config/gitleaks.toml?ref="+commit, "application/vnd.github.raw+json", 4<<20)
}

// install writes the gitleaks binary of release tag to dir, after checking
// its archive against the release's published checksums.
func (g github) install(ctx context.Context, tag, dir string) error {
	arch, ok := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x32"}[runtime.GOARCH]
	if !ok || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		return fmt.Errorf("gitleaks publishes no tar.gz for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	version := strings.TrimPrefix(tag, "v")
	name := fmt.Sprintf("gitleaks_%s_%s_%s.tar.gz", version, runtime.GOOS, arch)
	dl := g.web + "/" + upstream + "/releases/download/" + tag + "/"
	sums, err := g.get(ctx, dl+"gitleaks_"+version+"_checksums.txt", "", 1<<16)
	if err != nil {
		return err
	}
	want, err := checksum(sums, name)
	if err != nil {
		return err
	}
	archive, err := g.get(ctx, dl+name, "", 64<<20)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != want {
		return fmt.Errorf("%s does not match its published checksum", name)
	}
	bin, err := extract(archive, "gitleaks")
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return os.WriteFile(filepath.Join(dir, "gitleaks"), bin, 0o700) //nolint:gosec // a binary to run needs its execute bit
}

// checksum returns name's SHA-256 from a sha256sum-format listing.
func checksum(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if sum, file, ok := strings.Cut(sc.Text(), "  "); ok && file == name && len(sum) == 64 {
			return strings.ToLower(sum), nil
		}
	}
	return "", fmt.Errorf("the published checksums name no %s", name)
}

// extract returns the regular file name from a tar.gz archive.
func extract(archive []byte, name string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the archive holds no %s", name)
		}
		if err != nil {
			return nil, err
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 128<<20))
		}
	}
}

func (g github) getJSON(ctx context.Context, path string, v any) error {
	// A page of 100 gitleaks releases, notes included, was 2.5 MB.
	b, err := g.get(ctx, g.base+path, "application/vnd.github+json", 8<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

var client = &http.Client{Timeout: 5 * time.Minute}

// get reads url's body, failing past limit bytes. accept marks a GitHub API
// call.
func (g github) get(ctx context.Context, url, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
		req.Header.Set("X-Github-Api-Version", "2022-11-28")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s%s", url, resp.Status, rateLimit(resp))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: the body is over %d bytes", url, limit)
	}
	return b, nil
}

// rateLimit explains an answer that spent the unauthenticated GitHub API
// rate limit, which is per IP and resets hourly, or returns "". GitHub marks
// one with a 403 or 429 and x-ratelimit-remaining 0:
// https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
func rateLimit(resp *http.Response) string {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests ||
		resp.Header.Get("X-Ratelimit-Remaining") != "0" {
		return ""
	}
	when := "it resets"
	if reset, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
		when = time.Unix(reset, 0).UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf(" (the unauthenticated GitHub API rate limit is spent; rerun after %s)", when)
}

// lag returns the line comparing secretscan's pin with the newest release
// and with cplieger/ci's pin. The pins may differ on purpose, so a gap of
// one release reads as plain; a wider one opens the line with WARNING.
func lag(rels []release, pinned, ci string, now time.Time) (string, error) {
	at := func(tag string) (int, error) {
		i := slices.IndexFunc(rels, func(r release) bool { return r.Tag == tag })
		if i < 0 {
			return 0, fmt.Errorf("%s is not a gitleaks release", tag)
		}
		return i, nil
	}
	p, err := at(pinned)
	if err != nil {
		return "", err
	}
	c, err := at(ci)
	if err != nil {
		return "", err
	}
	wide := false
	// rels is newest first, so a pin at a higher index is the older one.
	behind := func(other int) string {
		switch n := p - other; {
		case n == 0:
			return "secretscan matches it"
		case n < 0:
			return fmt.Sprintf("secretscan is %d %s ahead", -n, plural(-n))
		default:
			wide = wide || n > 1
			days := int(now.Sub(rels[p-1].Published).Hours() / 24)
			return fmt.Sprintf("secretscan is %d %s behind, for %d days", n, plural(n), days)
		}
	}
	line := fmt.Sprintf("gitleaks pins: secretscan %s; newest release %s (%s); cplieger/ci %s (%s)",
		pinned, rels[0].Tag, behind(0), ci, behind(c))
	if wide {
		line = "WARNING: " + line
	}
	return line, nil
}

func plural(n int) string {
	if n == 1 {
		return "release"
	}
	return "releases"
}
