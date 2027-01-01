// Package agentimage puts the agent image of this daemon's release in place
// (GitHub #1291). The daemon runs it at start, `vornikctl doctor --fix` on
// demand. Design: https://docs.vornik.io,
// amendment 2026-12-24.
package agentimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"vornik.io/vornik/internal/imagemanifest"
	"vornik.io/vornik/internal/imageref"
)

// The two names this package may give an image. spawn.PodmanControl refuses
// any other.
const (
	Latest   = imageref.AgentRepo + ":latest"
	Previous = imageref.AgentRepo + ":previous"
)

// Release is what the host should run: the release's name, and the commit its
// images are built from when they are built on the host.
type Release struct {
	Name   string
	Commit string
}

// Image is what the labels of a present image claim. A claim can show that an
// image is outdated. It never makes a downloaded image trusted.
type Image struct {
	Present  bool
	ID       string
	Version  string
	Revision string
	// Digests are the registry digests the store holds the image under. Unlike
	// the labels, they are checked content.
	Digests []string
}

// Verdict is what the rule says about the image under Latest.
type Verdict string

// The verdicts.
const (
	NotJudged Verdict = "not_judged" // no release is known
	Right     Verdict = "right"
	Outdated  Verdict = "outdated" // another published build
	Missing   Verdict = "missing"
	BuiltHere Verdict = "built_here" // built on this host for something else, or unlabelled
	NotSigned Verdict = "not_signed" // names the release, but is not the image it signed
)

// releaseName matches a release; published also the builds of main that the
// project publishes. `git describe` of a local build matches neither.
var (
	releaseName = regexp.MustCompile(`^\d{4}\.\d{1,2}\.\d+$`)
	published   = regexp.MustCompile(`^(\d{4}\.\d{1,2}\.\d+|main-[0-9a-f]{7,40})$`)
)

// IsRelease reports whether a build version names a release.
func IsRelease(version string) bool { return releaseName.MatchString(version) }

// Judge applies the rule. The first case that fits wins.
func Judge(rel Release, img Image) Verdict {
	switch {
	case !IsRelease(rel.Name):
		return NotJudged
	case !img.Present:
		return Missing
	case img.Version == rel.Name:
		return Right
	case rel.Commit != "" && img.Revision == rel.Commit:
		return Right
	case published.MatchString(img.Version):
		return Outdated
	default:
		return BuiltHere
	}
}

// Store is the image store of the user the daemon runs as.
type Store interface {
	Inspect(ctx context.Context, ref string) (Image, error)
	Pull(ctx context.Context, ref string) error
	Tag(ctx context.Context, source, target string) error
}

// Digests returns the digest a release signed for one architecture.
type Digests func(ctx context.Context, release, arch string) (string, error)

// Mode says what Ensure may change.
type Mode int

// The modes, from the most careful.
const (
	Report  Mode = iota // nothing, and no request leaves the host
	Replace             // an outdated or missing image: the daemon
	Force               // every image that is not the release's: a person asked
)

// Result is what Ensure found and did.
type Result struct {
	Verdict Verdict
	Found   Image
	// Installed is the digest of the image Ensure put in place; empty when it
	// changed nothing.
	Installed string
	// Unverified says why a Right image was not compared with the signed
	// digest; empty when it was, or needs no comparison.
	Unverified string
}

// Ensure judges the image under Latest and, as far as mode allows, puts the
// one the release signed in its place. On an error Latest names the same image
// as before: podman's tag adds a name and takes none away.
func Ensure(ctx context.Context, rel Release, store Store, digests Digests, mode Mode) (Result, error) {
	img, err := store.Inspect(ctx, Latest)
	if err != nil {
		return Result{}, fmt.Errorf("read the agent image: %w", err)
	}
	res := Result{Verdict: Judge(rel, img), Found: img}
	if res.Verdict == NotJudged || builtFromRelease(rel, img) {
		return res, nil
	}
	if mode == Report {
		if res.Verdict == Right {
			res.Unverified = "the check does not use the network"
		}
		return res, nil
	}
	if res.Verdict == BuiltHere && mode != Force {
		return res, nil
	}
	digest, err := digests(ctx, rel.Name, runtime.GOARCH)
	if err != nil {
		err = fmt.Errorf("the signed digest of release %s: %w", rel.Name, err)
		if res.Verdict == Right {
			res.Unverified = err.Error()
			return res, nil
		}
		return res, err
	}
	if res.Verdict == Right {
		if slices.Contains(img.Digests, digest) {
			return res, nil
		}
		res.Verdict = NotSigned
		if mode != Force {
			return res, nil
		}
	}
	changed, err := install(ctx, rel, store, digest)
	switch {
	case err != nil:
		return res, err
	case changed:
		res.Installed = digest
	default:
		res.Verdict = Right
	}
	return res, nil
}

func builtFromRelease(rel Release, img Image) bool {
	return img.Present && rel.Commit != "" && img.Revision == rel.Commit
}

// install downloads the image by its signed digest and switches Latest to it.
// The old image stays as Previous. changed is false when another writer was first.
func install(ctx context.Context, rel Release, store Store, digest string) (changed bool, err error) {
	ref := imageref.AgentRepo + "@" + digest
	if err := store.Pull(ctx, ref); err != nil {
		return false, fmt.Errorf("pull %s: %w", ref, err)
	}
	// An image that does not name its release would be judged outdated and
	// downloaded again at every check.
	if got, err := store.Inspect(ctx, ref); err != nil {
		return false, fmt.Errorf("read the downloaded image: %w", err)
	} else if got.Version != rel.Name {
		return false, fmt.Errorf("the image that release %s signed names version %q", rel.Name, got.Version)
	}
	// The download takes a minute or more. When another writer (vornik-cloud's
	// upgrade, doctor --fix) finished meanwhile, there is nothing left to do.
	now, err := store.Inspect(ctx, Latest)
	if err != nil {
		return false, fmt.Errorf("read the agent image: %w", err)
	}
	if slices.Contains(now.Digests, digest) {
		return false, nil
	}
	if now.Present {
		// By id, not as Latest: a second writer may move Latest between the
		// read above and here, and Previous would then name the new image.
		if err := store.Tag(ctx, now.ID, Previous); err != nil {
			return false, fmt.Errorf("keep the old image as %s: %w", Previous, err)
		}
	}
	if err := store.Tag(ctx, ref, Latest); err != nil {
		return false, fmt.Errorf("name %s %s: %w", ref, Latest, err)
	}
	return true, nil
}

// InspectFormat is the podman format Parse reads.
const InspectFormat = `{"Id":{{json .ID}},"Labels":{{json .Labels}},"RepoDigests":{{json .RepoDigests}}}`

// Parse reads a present image from podman's answer to InspectFormat.
func Parse(answer []byte) (Image, error) {
	var a struct {
		ID          string            `json:"Id"`
		Labels      map[string]string // null when the image has none
		RepoDigests []string
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return Image{}, fmt.Errorf("podman's answer about the image: %w", err)
	}
	if a.ID == "" {
		return Image{}, errors.New("podman's answer about the image has no id")
	}
	img := Image{
		Present:  true,
		ID:       a.ID,
		Version:  a.Labels["org.opencontainers.image.version"],
		Revision: a.Labels["org.opencontainers.image.revision"],
	}
	for _, d := range a.RepoDigests {
		if _, digest, ok := strings.Cut(d, "@"); ok {
			img.Digests = append(img.Digests, digest)
		}
	}
	return img, nil
}

// PackagedRelease is the release of a packaged install, from the record the
// package installed. ok is false without a record, and while the package on
// disk is not the running daemon's (upgraded, not restarted yet).
func PackagedRelease(rec *imagemanifest.ReleaseRecord, daemonVersion string) (rel Release, ok bool) {
	if rec == nil || rec.Release != daemonVersion || !IsRelease(daemonVersion) {
		return Release{}, false
	}
	commit, _ := rec.SourceCommit()
	return Release{Name: rec.Release, Commit: commit}, true
}
