// Command vornik-images prints the container-image manifest for shell
// consumers (vornik-update.sh, the Makefile image targets,
// install-enterprise).
//
// It exists so those paths and the daemon's image_freshness doctor check read
// the SAME rows. Before 2026-08-25 each consumer carried its own idea of which
// images exist and when they are needed, which is how the cluster tags ended
// up with no builder at all and how a CE customer went six weeks without an
// agent image.
//
// Usage:
//
//	vornik-images            # rows whose condition holds on THIS host
//	vornik-images -all       # every row, conditions ignored
//	vornik-images -record F  # write a record of this machine's images to F
//	vornik-images -record-release V -record-out F
//	                         # write the image record release V ships to F
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"vornik.io/vornik/internal/imagemanifest"
	"vornik.io/vornik/internal/imagemanifest/hostprobe"
)

func main() {
	all := flag.Bool("all", false, "print every manifest row, ignoring host conditions")
	record := flag.String("record", "", "write the release image record from LOCAL images to this path (dev boxes)")
	recordRelease := flag.String("record-release", "", "write the image record that the package of this release ships (needs -record-out)")
	recordOut := flag.String("record-out", "", "the path -record-release writes to")
	obtain := flag.Bool("obtain", false, "obtain deployable images (pull by digest where published), then print the rows that still need a local build")
	flag.Parse()

	if *recordRelease != "" || *recordOut != "" {
		if err := writeReleaseRecord(*recordOut, *recordRelease); err != nil {
			fmt.Fprintf(os.Stderr, "vornik-images: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if *record != "" {
		if err := writeRecord(*record); err != nil {
			fmt.Fprintf(os.Stderr, "vornik-images: %v\n", err)
			os.Exit(1)
		}
		return
	}

	images := imagemanifest.All()
	if !*all {
		images = imagemanifest.Deployable(hostprobe.HostProber{})
	}

	// -obtain decides, pulls and records; what it prints is what still needs a
	// LOCAL BUILD, in the same columns. See obtain.go for why the split falls
	// here (design §S2.3 — the skip rule must have ONE owner).
	if *obtain {
		head, err := exec.Command("git", "rev-parse", "HEAD").Output()
		if err != nil {
			fmt.Fprintf(os.Stderr, "vornik-images: cannot read git HEAD: %v\n", err)
			os.Exit(1)
		}
		images, err = runObtain(images, obtainOpts{
			arch:       runtime.GOARCH,
			head:       strings.TrimSpace(string(head)),
			recordPath: imagemanifest.RecordPath,
			inspect:    podmanInspect,
			resolve:    skopeoResolve,
			pull:       podmanPull,
			tag:        podmanTag,
			remove:     podmanRemove,
			log:        func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) },
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "vornik-images: %v\n", err)
			os.Exit(1)
		}
	}
	if _, err := fmt.Fprint(os.Stdout, imagemanifest.EmitRows(images)); err != nil {
		fmt.Fprintf(os.Stderr, "vornik-images: %v\n", err)
		os.Exit(1)
	}
}

// cleanCommit matches a 40-char lowercase sha with NO -dirty suffix.
var cleanCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// writeRecord emits what this build DECLARES its images to be, for the package
// to ship (design §5.1).
//
// It REFUSES a dirty worktree. VORNIK_REVISION appends "-dirty" when the tree
// is modified, and a record naming such a commit describes a tree that exists
// on exactly one machine and can never be reproduced or verified by anyone —
// a release error, not a value worth recording. A dev box simply gets no
// record, which lands it on the record-absent path: the correct description of
// a dev box.
func writeRecord(path string) error {
	// THE IMAGES ARE THE SOURCE OF TRUTH, NOT THE WORKING TREE.
	//
	// This read HEAD until 2026-08-29, and the first real release run proved
	// why that is wrong: images were built at f67607ef, one commit landed
	// (touching no image), and the record then claimed source_commit 50dfce25
	// for artifacts built from something else. A provenance record that states
	// what the TREE says rather than what the ARTIFACT says is not provenance —
	// it is a plausible-looking assertion nobody can check, and the gap widens
	// every time a release does the ordinary thing of committing between
	// building and packaging.
	//
	// Each image is labelled org.opencontainers.image.revision at build time.
	// Reading that per image also makes a MIXED set self-detecting: the record's
	// own "one record describes one build" validation refuses images whose
	// commits disagree, so a stale image cannot slip into a release record.
	commit, err := imageRevision(imagemanifest.AgentImageTag)
	if err != nil {
		return fmt.Errorf("cannot read the agent image's build revision: %w\n"+
			"  Run `make build-images` first — the record describes images that exist", err)
	}
	if !cleanCommit.MatchString(commit) {
		// Guidance goes to stderr, not into the error value: an error string
		// is a single clause by convention (ST1005), and the operator needs
		// three lines of it.
		fmt.Fprint(os.Stderr,
			"\nA record names the build a release DECLARES, so it must name a commit anyone\n"+
				"can check out. A <sha>-dirty image was built from a tree that exists on\n"+
				"exactly one machine and can never be reproduced or verified.\n\n"+
				"Commit your changes, re-run `make build-images`, then record. Dev boxes\n"+
				"need no record.\n\n")
		return fmt.Errorf("refusing to write an image record: the agent image was built from "+
			"a dirty worktree (revision %q)", commit)
	}

	images := imagemanifest.All()
	rec := imagemanifest.ReleaseRecord{
		Version:      imagemanifest.RecordVersion,
		RecordSource: imagemanifest.RecordSourceLocal,
		Images:       make([]imagemanifest.ImageRecord, 0, len(images)),
	}
	for _, img := range images {
		digest, err := imageDigest(img.Tag)
		if err != nil {
			return fmt.Errorf("%s: %w\n"+
				"  Every manifest image must be built before the record is written — "+
				"run `make build-images` first", img.Tag, err)
		}
		rev, err := imageRevision(img.Tag)
		if err != nil {
			return fmt.Errorf("%s: cannot read its build revision: %w", img.Tag, err)
		}
		// Recorded per image on purpose. If one image is stale the commits
		// disagree, and LoadReleaseRecord refuses the whole record rather than
		// letting a release ship a mixed set described as one build.
		// A host-built image gets NO digest: it is built on each machine, so a
		// digest recorded here could never match one and would produce a check
		// that always fails. Registry images carry this machine's architecture
		// only — the local mode cannot know what other platforms were
		// published. Packages use -record-release instead.
		entry := imagemanifest.ImageRecord{Tag: img.Tag, SourceCommit: rev}
		if entry.IsRegistryPinned() {
			entry.Digests = map[string]string{runtime.GOARCH: digest}
		}
		rec.Images = append(rec.Images, entry)
	}
	rec.Count = len(rec.Images)

	return writeRecordFile(path, rec)
}

func imageDigest(tag string) (string, error) {
	out, err := exec.Command("podman", "image", "inspect", tag,
		"--format", "{{.Digest}}").Output()
	if err != nil {
		return "", fmt.Errorf("cannot read digest (image not built?): %w", err)
	}
	digest := strings.TrimSpace(string(out))
	if digest == "" {
		return "", fmt.Errorf("podman reported an empty digest")
	}
	return digest, nil
}

// imageRevision reads the commit an image was BUILT from, out of the OCI
// revision label the Containerfile stamps. Authoritative in a way the working
// tree is not: it describes the artifact rather than the checkout.
func imageRevision(tag string) (string, error) {
	out, err := exec.Command("podman", "image", "inspect", tag,
		"--format", "{{index .Labels \"org.opencontainers.image.revision\"}}").Output()
	if err != nil {
		return "", fmt.Errorf("podman inspect failed (image not built?): %w", err)
	}
	rev := strings.TrimSpace(string(out))
	if rev == "" || rev == "<no value>" {
		return "", fmt.Errorf("image carries no org.opencontainers.image.revision label; " +
			"rebuild it so its provenance is recordable")
	}
	return rev, nil
}

// writeReleaseRecord writes the record a package ships: the release's name and
// the commit it is built from. It reads neither images nor a registry, because
// the release's agent image does not exist yet (GitHub #1246).
func writeReleaseRecord(path, release string) error {
	if path == "" || release == "" {
		return errors.New("-record-release and -record-out go together")
	}
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("cannot read git HEAD: %w", err)
	}
	rec, err := imagemanifest.BuildReleaseRecord(imagemanifest.All(), release, strings.TrimSpace(string(out)))
	if err != nil {
		return err
	}
	return writeRecordFile(path, rec)
}

// writeRecordFile writes a record, creating its directory: build/ and dist/
// are build output and absent on a clean checkout.
func writeRecordFile(path string, rec any) error {
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("cannot create %s: %w", filepath.Dir(path), err)
	}
	return os.WriteFile(path, append(body, '\n'), 0o644)
}
