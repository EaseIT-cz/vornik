package imagemanifest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The release record names the release, never a digest (GitHub #1246,
// provenance design, amendment 2026-12-23): the package is built before the
// release's agent image exists, so any digest in it is another build's.

const agentRepo = "ghcr.io/easeit-cz/vornik-agent"

func TestBuildReleaseRecord_NamesTheReleaseAndNoDigest_1246(t *testing.T) {
	rec, err := BuildReleaseRecord([]Image{
		{Tag: AgentImageTag},
		{Tag: "localhost/vornik-broker:latest"},
		{Tag: "test-image:latest", Condition: ConditionTest},
	}, "2026.12.8", goodCommit)
	if err != nil {
		t.Fatalf("BuildReleaseRecord: %v", err)
	}
	if rec.Release != "2026.12.8" || rec.RecordSource != RecordSourceRelease {
		t.Errorf("release=%q source=%q", rec.Release, rec.RecordSource)
	}
	// A test-only image is not part of a release (found 2026-09-02 by running
	// the recorder for real).
	if rec.Count != 2 || len(rec.Images) != 2 {
		t.Fatalf("count=%d images=%d, want 2 and 2 without the test image", rec.Count, len(rec.Images))
	}
	for _, img := range rec.Images {
		if len(img.Digests) != 0 {
			t.Errorf("%s carries digests %v; the package cannot know them", img.Tag, img.Digests)
		}
		if img.SourceCommit != goodCommit {
			t.Errorf("%s source_commit = %q", img.Tag, img.SourceCommit)
		}
	}
	// It survives the loader a host reads it with.
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReleaseRecord(writeRecord(t, string(body))); err != nil {
		t.Errorf("the loader refuses the record the hook writes: %v", err)
	}
}

func TestBuildReleaseRecord_RefusesWhatCannotBeChecked_1246(t *testing.T) {
	for _, tc := range []struct{ name, release, commit string }{
		{"no release", "", goodCommit},
		{"a release that is no image tag", "2026.12.8; echo", goodCommit},
		{"an unexpanded template", "{{ .Version }}", goodCommit},
		{"a dirty commit", "2026.12.8", goodCommit + "-dirty"},
	} {
		if _, err := BuildReleaseRecord([]Image{{Tag: AgentImageTag}}, tc.release, tc.commit); err == nil {
			t.Errorf("%s was accepted", tc.name)
		}
	}
}

func TestReleaseRecord_ReleaseAndDigestsExcludeEachOther_1246(t *testing.T) {
	row := func(digests string) string {
		return `{"tag":"` + AgentImageTag + `",` + digests + `"source_commit":"` + goodCommit + `"}`
	}
	digests := `"digests":{"amd64":"sha256:` + hex64 + `"},`
	for _, tc := range []struct {
		name, body string
		corrupt    bool
	}{
		{"release, no digest", `{"version":2,"count":1,"record_source":"release","release":"2026.12.8","images":[` + row("") + `]}`, false},
		{"release with a digest", `{"version":2,"count":1,"record_source":"release","release":"2026.12.8","images":[` + row(digests) + `]}`, true},
		{"release source naming none", `{"version":2,"count":1,"record_source":"release","images":[` + row("") + `]}`, true},
		{"a digest record naming a release", `{"version":2,"count":1,"record_source":"registry","release":"2026.12.8","images":[` + row(digests) + `]}`, true},
		// What packages up to 2026.12.7 installed must stay readable.
		{"a digest record as installed before", `{"version":2,"count":1,"record_source":"registry","images":[` + row(digests) + `]}`, false},
	} {
		_, err := LoadReleaseRecord(writeRecord(t, tc.body))
		if IsCorrupt(err) != tc.corrupt || (err == nil) == tc.corrupt {
			t.Errorf("%s: err = %v, want corrupt=%v", tc.name, err, tc.corrupt)
		}
	}
}

// Obtain resolves the release's own tag, not the checkout's commit.
func TestResolveTarget_ReleaseRecordResolvesTheReleaseTag_1246(t *testing.T) {
	rec, err := BuildReleaseRecord([]Image{{Tag: AgentImageTag}}, "2026.12.8", goodCommit)
	if err != nil {
		t.Fatal(err)
	}
	outage := errors.New("dial tcp: i/o timeout")
	for _, tc := range []struct {
		name        string
		digest      string
		lookupErr   error
		wantReached bool
		local       LocalImage
		wantAction  ObtainAction
	}{
		{"published", digestA, nil, true, LocalImage{Present: true, Digests: []string{digestB}}, ActionPull},
		{"already held", digestA, nil, true, LocalImage{Present: true, Digests: []string{digestA}}, ActionSkip},
		{"never published", "", ErrReferenceAbsent, true, LocalImage{Present: true}, ActionBuild},
		{"registry unreachable", "", outage, false, LocalImage{Present: true}, ActionLeave},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			got, err := ResolveTarget(AgentImageTag, rec, "amd64", eeHead, func(ref string) (string, error) {
				asked = ref
				return tc.digest, tc.lookupErr
			})
			if err != nil {
				t.Fatalf("ResolveTarget: %v", err)
			}
			if want := agentRepo + ":2026.12.8"; asked != want || got.ResolvedFrom != want {
				t.Errorf("asked %q, resolved from %q, want %q", asked, got.ResolvedFrom, want)
			}
			if got.Digest != tc.digest || got.RegistryReached != tc.wantReached {
				t.Errorf("target = %+v", got)
			}
			if action, _ := Decide(AgentImageTag, tc.local, got); action != tc.wantAction {
				t.Errorf("action = %v, want %v", action, tc.wantAction)
			}
		})
	}
}

// RATCHET. The signed list must cover every architecture the packages are built
// for. release-image-digests.sh refuses a list without its platforms, and its
// platforms are a second statement of the goreleaser matrix. On 2026-09-02 the
// published image had no arm64 build while the packages did.
func TestSignedPlatformsMatchGoreleaser(t *testing.T) {
	read := func(path, pattern string) []string {
		raw, err := os.ReadFile(filepath.Join("..", "..", path))
		if os.IsNotExist(err) {
			t.Skipf("%s is not in this tree (Community export)", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		matches := regexp.MustCompile(pattern).FindAllStringSubmatch(string(raw), -1)
		if len(matches) == 0 {
			t.Fatalf("%s: nothing matches %s, so this ratchet can no longer read it", path, pattern)
		}
		seen := map[string]bool{}
		for _, m := range matches {
			for _, a := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' }) {
				seen[a] = true
			}
		}
		out := make([]string, 0, len(seen))
		for a := range seen {
			out = append(out, a)
		}
		sort.Strings(out)
		return out
	}
	built := read(".goreleaser.enterprise.yaml", `(?m)^\s*goarch:\s*\[([^\]]*)\]`)
	signed := read("scripts/release-image-digests.sh", `(?m)^platforms=\(([^)]*)\)`)
	if strings.Join(built, " ") != strings.Join(signed, " ") {
		t.Errorf("packages are built for %v, but the agent digests are signed for %v", built, signed)
	}
}
