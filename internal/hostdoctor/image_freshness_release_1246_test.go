package hostdoctor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/imagemanifest"
)

// GitHub #1246. Release 2026.12.7 named two agent images: the signed digest
// file named the image built from the release tag, and images.json in the
// package named the development build `:latest` pointed at when the package was
// built. Doctor called the signed image outdated and the development build
// current. Digests and labels below were read from that release on 2026-12-23
// (provenance design, amendment 2026-12-23).

const (
	release1246     = "2026.12.7"
	eeCommit1246    = "2bcafeef2b0bc8dbf6214a89a52aa277d5b50c01"
	signedARM64     = "sha256:c6979e0c10812abcd6e0405e72786a395190a03c5b485c67fe8cbfcf82676c62"
	signedCECommit  = "78d90b507e6dc21db1f6d47ddf50efcb8f028b4b"
	develARM64      = "sha256:9761704b7c6559686225585a02de913ae114d134dbd3320dafa6e57c30132dcd"
	develCECommit   = "3d9292d6ac57c70d43fa93bc4eb3b18fe8571f9a"
	previousARM64   = "sha256:445176bdfda245c85afda032c0bb36f6a9f6d323c90624f9319f896b98dd975c"
	previousCEBuild = "d5a687e53745e29a66d1b9442ea290b691787f4e"
)

// stubPodman puts a podman on PATH that holds one image, so the check runs
// through its real readers. An empty label prints podman's "<no value>".
func stubPodman(t *testing.T, digest, revision, version string) {
	t.Helper()
	label := func(v string) string {
		if v == "" {
			return "<no value>"
		}
		return v
	}
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "image exists "*) exit 0 ;;
  *image.revision*) echo '%s' ;;
  *image.version*) echo '%s' ;;
  *.Digest*) echo '%s' ;;
  *) echo "unexpected podman $*" >&2; exit 1 ;;
esac
`, label(revision), label(version), digest)
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// releaseChecker reads the record the packaging hook writes, from disk.
func releaseChecker(t *testing.T) *Checker {
	t.Helper()
	rec, err := imagemanifest.BuildReleaseRecord(imagemanifest.All(), release1246, eeCommit1246)
	if err != nil {
		t.Fatalf("BuildReleaseRecord: %v", err)
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "images.json")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return &Checker{
		imageProber:        onlyAgentProber{},
		daemonRevisionFunc: func() (string, bool) { return eeCommit1246[:12], true },
		imageRecordFunc: func() (*imagemanifest.ReleaseRecord, error) {
			return imagemanifest.LoadReleaseRecord(path)
		},
	}
}

func TestImageFreshness_SignedReleaseImageIsCurrent_1246(t *testing.T) {
	cases := []struct {
		name, digest, revision, version, want string
	}{
		{"the signed release image", signedARM64, signedCECommit, "2026.12.7", "OK"},
		{"the development build the package named", develARM64, develCECommit, "main-3d9292d6ac57", "WARNING"},
		{"the previous release's image", previousARM64, previousCEBuild, "2026.12.6", "WARNING"},
		{"a local build of the release's own commit", signedARM64, eeCommit1246, "anything", "OK"},
		// Equality, never a prefix: each of these is another build.
		{"a modified tree", signedARM64, signedCECommit, "2026.12.7-dirty", "WARNING"},
		{"commits after the tag", signedARM64, signedCECommit, "2026.12.7-3-gabcdef0", "WARNING"},
		{"a longer version", signedARM64, signedCECommit, "2026.12.70", "WARNING"},
		{"no version label", signedARM64, signedCECommit, "", "WARNING"},
		{"no labels at all", signedARM64, "", "", "WARNING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubPodman(t, tc.digest, tc.revision, tc.version)
			got := releaseChecker(t).checkImageFreshness(context.Background())
			if got.Status != tc.want {
				t.Fatalf("status = %q, want %q\nmessage: %s\nitems: %v", got.Status, tc.want, got.Message, got.Items)
			}
		})
	}
}

// The warning says what the image is, what the release is, and what to run.
func TestImageFreshness_OutdatedAgentNamesTheFix_1246(t *testing.T) {
	stubPodman(t, develARM64, develCECommit, "main-3d9292d6ac57")
	got := releaseChecker(t).checkImageFreshness(context.Background())
	text := strings.Join(got.Items, "\n")
	for _, want := range []string{
		"main-3d9292d6ac57",
		"podman pull ghcr.io/easeit-cz/vornik-agent:2026.12.7",
		"podman tag ghcr.io/easeit-cz/vornik-agent:2026.12.7 " + imagemanifest.AgentImageTag,
		"make build-agent",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the finding does not mention %q: %s", want, text)
		}
	}
}

// A host-built image is still judged by its commit alone: a version label
// that names the release does not excuse another commit.
func TestImageFreshness_HostBuiltImageIgnoresTheVersionLabel_1246(t *testing.T) {
	stubPodman(t, signedARM64, develCECommit, release1246)
	h := releaseChecker(t)
	rec, err := h.loadRecord()
	if err != nil {
		t.Fatal(err)
	}
	const hostBuilt = "localhost/vornik:thin"
	if _, ok := rec.Lookup(hostBuilt); !ok {
		t.Skipf("%s is not in this edition's manifest", hostBuilt)
	}
	line, matched := h.compareToRecord(context.Background(), rec, imagemanifest.Image{Tag: hostBuilt})
	if matched || line == "" {
		t.Fatalf("matched=%v line=%q; a host-built image of another commit must warn", matched, line)
	}
}
