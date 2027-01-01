package agentimage

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// releaseKey is the public half of the key that signs every release.
//
//go:embed vornik-release.asc
var releaseKey []byte

const (
	// ReleasesURL is where the Community release carries the signed file.
	ReleasesURL = "https://github.com/EaseIT-cz/vornik/releases/download"
	digestsFile = "vornik-agent-digests.txt"

	fetchTimeout = 30 * time.Second
	maxFile      = 64 << 10
)

// ErrNotPublished says that the release has no signed file yet. It follows the package
// by about two hours.
var ErrNotPublished = errors.New("the release has not published its signed agent digests yet")

var digestLine = regexp.MustCompile(`^([0-9a-f]{64})  vornik-agent@(\S+)$`)

// verifiedDigest checks the signature and returns the digest the file names
// for one release and architecture.
func verifiedDigest(key, text, signature []byte, release, arch string) (string, error) {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(key))
	if err != nil {
		return "", fmt.Errorf("release key: %w", err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(text), bytes.NewReader(signature), nil); err != nil {
		return "", fmt.Errorf("the signature of %s is not the release key's: %w", digestsFile, err)
	}
	want := release + "/linux-" + arch
	for line := range strings.Lines(string(text)) {
		if m := digestLine.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil && m[2] == want {
			return "sha256:" + m[1], nil
		}
	}
	return "", fmt.Errorf("the signed file names no agent image for %s", want)
}

// SignedDigests reads the digests from a release's public page. client must be
// guarded (netguard) and set a timeout.
func SignedDigests(client *http.Client, baseURL string) Digests {
	return func(ctx context.Context, release, arch string) (string, error) {
		url := baseURL + "/" + release + "/" + digestsFile
		text, err := fetch(ctx, client, url)
		if err != nil {
			return "", err
		}
		signature, err := fetch(ctx, client, url+".asc")
		if err != nil {
			return "", err
		}
		return verifiedDigest(releaseKey, text, signature, release, arch)
	}
}

func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotPublished
	default:
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, maxFile)
	}
	return body, nil
}
