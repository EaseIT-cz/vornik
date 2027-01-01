package imagemanifest

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SkopeoIndexReader reads published manifests with `skopeo inspect --raw`.
//
// skopeo rather than podman: reading an index must NOT pull it. `podman manifest
// inspect` populates local storage, which on a release runner means downloading
// every platform of every image to learn digests we already have names for.
type SkopeoIndexReader struct {
	// Run executes skopeo and returns stdout. Injectable for tests.
	Run func(args ...string) ([]byte, error)
}

// PlatformDigests returns architecture → manifest digest for one tag.
func (s SkopeoIndexReader) PlatformDigests(tag string) (map[string]string, error) {
	if s.Run == nil {
		return nil, fmt.Errorf("skopeo runner not configured")
	}
	ref := "docker://" + strings.TrimPrefix(tag, "docker://")
	out, err := s.Run("inspect", "--raw", ref)
	if err != nil {
		return nil, err
	}
	return platformDigestsFromIndex(out)
}

// platformDigestsFromIndex parses an OCI image index (or a Docker manifest
// list) into architecture → manifest digest.
//
// A SINGLE-PLATFORM manifest is rejected rather than guessed at. If a tag
// resolves to one image instead of an index, the release published one
// architecture — which was true of the agent image until 2026-09-02 and left
// arm64 hosts unable to pull the image their package named. Recording it as
// though it covered every platform would hide exactly that.
func platformDigestsFromIndex(raw []byte) (map[string]string, error) {
	var idx struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				Architecture string `json:"architecture"`
				OS           string `json:"os"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("manifest is not valid JSON: %w", err)
	}
	if len(idx.Manifests) == 0 {
		return nil, fmt.Errorf("tag resolves to a single-platform image, not a multi-arch index — " +
			"a release that publishes one architecture leaves the others unable to pull it")
	}
	out := make(map[string]string, len(idx.Manifests))
	for _, m := range idx.Manifests {
		arch := m.Platform.Architecture
		if arch == "" || arch == "unknown" {
			continue // attestation manifest, not a platform
		}
		// linux only: these images run in containers on this daemon.
		if m.Platform.OS != "" && m.Platform.OS != "linux" {
			continue
		}
		out[arch] = m.Digest
	}
	return out, nil
}
