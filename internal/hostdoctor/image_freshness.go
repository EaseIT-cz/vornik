package hostdoctor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/imagemanifest"
	"vornik.io/vornik/internal/imagemanifest/hostprobe"
)

// errImageAbsent reports that an image is not present in local storage.
// Distinguished from a real inspect failure because the two get opposite
// verdicts: an absent image is checkAgentImages' to report, while a broken
// inspect means this check cannot answer and must say so.
var errImageAbsent = errors.New("image not present in local storage")

// revisionLabel is the OCI label every vornik image is built with. The value
// is the commit the image was built from — see the design's §3 and the
// provenance block in each Containerfile.
const revisionLabel = "org.opencontainers.image.revision"

// versionLabel is the OCI label naming the release an image was built for. The
// Community workflow sets it to the release tag, or to "main-<commit>" for a
// development build.
const versionLabel = "org.opencontainers.image.version"

// realImageRevision reads an image's build revision from its labels.
func realImageRevision(ctx context.Context, image string) (string, bool, error) {
	return realImageLabel(ctx, image, revisionLabel)
}

// realImageLabel reads one label of an image, reporting whether it is set.
//
// A label read, not a container run: checkAgentImageUID has to `podman run`
// because the agent's baked uid comes from `USER vornik:vornik`, a name, and
// is therefore not in the metadata. A label is metadata, so this costs one
// inspect — which matters for a check that runs on every doctor invocation.
func realImageLabel(ctx context.Context, image, label string) (string, bool, error) {
	podmanPath, err := exec.LookPath("podman")
	if err != nil {
		return "", false, err
	}

	existsCtx, cancelExists := context.WithTimeout(ctx, 5*time.Second)
	defer cancelExists()
	if err := exec.CommandContext(existsCtx, podmanPath, "image", "exists", image).Run(); err != nil {
		return "", false, errImageAbsent
	}

	inspectCtx, cancelInspect := context.WithTimeout(ctx, 5*time.Second)
	defer cancelInspect()
	out, err := exec.CommandContext(inspectCtx, podmanPath, "image", "inspect", image,
		"--format", fmt.Sprintf("{{index .Labels %q}}", label)).Output()
	if err != nil {
		return "", false, err
	}

	value := strings.TrimSpace(string(out))
	// podman renders a missing label as the empty string or "<no value>"
	// depending on version; both mean the image predates labelling.
	if value == "" || value == "<no value>" {
		return "", false, nil
	}
	return value, true, nil
}

// checkImageFreshness reports whether the images this deployment uses were
// built from the same commit as the running daemon.
//
// It exists because nothing asked that question. checkAgentImages runs
// `podman image exists` and stops there, so a six-week-old image reported OK
// — an affirmative all-clear, which is worse than silence. That is how a CE
// customer ran the documented update path for weeks while
// localhost/vornik-agent:latest stayed frozen at install date, leaving commit
// 356e74cd (a security fix spanning internal/agenttools AND the agent
// entrypoint) half-applied.
//
// The two checks are deliberately separate and stay that way: one asks *can a
// container start*, the other asks *is it the right code*. Collapsing them
// would let a fix for one silently change the other's verdict.
//
// Severity is WARNING, never ERROR. A deliberate pin is legitimate — the
// benchmark host runs its own :bench tag so a bench rebuild cannot reach
// production's agents — and an ERROR would fail a correct setup. There is no
// per-image suppression: a flag that silences drift would recreate exactly the
// affirmative all-clear this check was written to remove.
// realImageDigest reads an image's manifest digest.
//
// podman computes one for a LOCALLY BUILT, never-pushed image and records it in
// RepoDigests — Docker does not, leaving RepoDigests empty until push. That
// difference is why a digest is usable on the packaged path at all, and it was
// verified on the reference host before the design relied on it.
func realImageDigest(ctx context.Context, image string) (string, error) {
	podmanPath, err := exec.LookPath("podman")
	if err != nil {
		return "", err
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(inspectCtx, podmanPath, "image", "inspect", image,
		"--format", "{{.Digest}}").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// checkImageFreshness reports whether the images this deployment uses are the
// ones this release declares, AND whether the running daemon is that release.
//
// TWO COMPARISONS, NOT ONE (design §5.2.0). Draft v2 of the design compared only
// the image against the record and was wrong in a mundane way: an rpm upgrade
// replaces /usr/bin/vornik-enterprise on disk while the RUNNING PROCESS keeps
// executing the old binary until the unit is restarted. So minutes after
// `dnf upgrade` a host has record=N, image=N, running daemon=N-1 — a genuinely
// half-applied state that a single comparison reports as OK.
//
//  1. image  <-> record : is this image the build the release declares?
//  2. record <-> daemon : is the running daemon actually that release?
//
// The worse of the two is reported, and (2) yields a message naming its own fix
// rather than a generic drift notice.
//
// Severity stays WARNING, never ERROR: a deliberate pin is legitimate and an
// ERROR would fail a correct setup. The gain here is PRECISION — the routine,
// correct case stops warning, so a warning means something again.
func (h *Checker) checkImageFreshness(ctx context.Context) Check {
	const name = "image_freshness"

	daemonRev, ok := h.resolveDaemonRevision()
	if !ok {
		// An unstamped build has nothing to compare against. That is the
		// build's shortcoming, not the image's, and warning about it
		// would train operators to ignore this check.
		return Check{
			Name:    name,
			Status:  "OK",
			Message: "daemon build carries no VCS revision, so images cannot be compared against it",
		}
	}

	rec, err := h.loadRecord()
	switch {
	case errors.Is(err, imagemanifest.ErrRecordAbsent):
		// Correct and silent: a source install declares no record.
		return h.legacyFreshness(ctx, daemonRev)
	case err != nil:
		// CORRUPT IS NOT ABSENT. The provenance check is not running, on a
		// host that believes it is, so say exactly that.
		return Check{
			Name:   name,
			Status: "WARNING",
			Message: "image record is unreadable, so the provenance check is DISABLED: no image was compared with this release. " +
				"Reinstall the package to restore it.",
			Items: []string{err.Error()},
		}
	}

	prober := h.prober()

	var okCount int
	var warn []string
	var warned []string // tags, for the aggregate line

	// Comparison 2, first: it describes the whole deployment rather than one
	// image, and its remedy is the one an operator can act on immediately.
	if recCommit, has := rec.SourceCommit(); has && !revisionsMatch(recCommit, daemonRev) {
		warned = append(warned, "daemon")
		warn = append(warn, fmt.Sprintf(
			"running daemon is %s but this release declares %s — the package was upgraded "+
				"and the daemon has not been restarted: systemctl restart vornik-enterprise",
			shortRev(daemonRev), shortRev(recCommit)))
	}

	// Comparison 1, per image.
	for _, img := range imagemanifest.Deployable(prober) {
		line, matched := h.compareToRecord(ctx, rec, img)
		switch {
		case matched:
			okCount++
		case line != "":
			warned = append(warned, img.Tag)
			warn = append(warn, line)
		}
	}

	sort.Strings(warn)

	// Contract C5 (Stage 2, 2026-09-06): say how each image got here.
	//
	// This cannot be inspected after the fact. §5.2 established by running it
	// that podman writes a RepoDigests entry even for a never-pushed local
	// build, and once a pull has happened the revision label is the CE commit
	// the image was built from — indistinguishable from a host that built at
	// that commit. So the obtain step writes it down and this reads it back.
	//
	// A HOST WITH NO RECORD IS NORMAL, not a fault: any install predating
	// Stage 2, and any image obtained outside the update path. Absent is
	// reported as unknown rather than guessed, because a guess here is exactly
	// the "examined and clean" / "never examined" conflation the tenets forbid.
	provenance := obtainProvenanceSummary()

	if len(warn) == 0 {
		msg := fmt.Sprintf("%d checked, all match the build this release declares (%s)",
			okCount, shortRev(daemonRev))
		if provenance != "" {
			msg += ". " + provenance
		}
		return Check{Name: name, Status: "OK", Message: msg}
	}

	// AGGREGATE FIRST, detail after. One image passing must not read as the
	// deployment passing: an operator who reads "agent OK" and stops has been
	// told the opposite of the truth when broker is stale. The aggregate can
	// never be greener than its worst row.
	sort.Strings(warned)
	return Check{
		Name:   name,
		Status: "WARNING",
		Message: fmt.Sprintf("%d OK, %d WARNING (%s). Agent-side code ships INSIDE these images, "+
			"so a release that changed both the daemon and an image is only half-applied here.%s",
			okCount, len(warn), strings.Join(warned, ", "), provenanceSuffix(provenance)),
		Items: warn,
	}
}

// compareToRecord is comparison 1 for one image: matched when it is the build
// the release record declares, else the warning line to report. Neither means
// the image is absent, which checkAgentImages owns.
func (h *Checker) compareToRecord(
	ctx context.Context,
	rec *imagemanifest.ReleaseRecord,
	img imagemanifest.Image,
) (line string, matched bool) {
	readRevision, readDigest := h.revisionReader(), h.digestReader()
	declared, hasEntry := rec.Lookup(img.Tag)
	if !hasEntry {
		return fmt.Sprintf("%s: not declared by this release, so it cannot be verified", img.Tag), false
	}

	// DIGEST FIRST. An image pulled from the registry was built in the
	// public CE tree, so its revision label is a CE commit while the
	// record declares an EE one — they can never match, because the export
	// maps one tree onto the other. A digest needs no such mapping, so an
	// exact digest is both the strongest statement available and the only
	// one that works across that boundary.
	// The digest compared is THIS HOST'S ARCHITECTURE. A release publishes
	// one manifest per platform, and a host observes its own — comparing
	// against another architecture's digest, or against the manifest-list
	// digest, fails on every host forever.
	//
	// A host-built image has no digest by design (it builds its own, so no
	// recorded value could match) and falls straight through to the commit
	// comparison, which is the only cross-machine statement available for it.
	declaredDigest, haveDigest := declared.DigestForArch(runtime.GOARCH)
	if readDigest != nil && haveDigest {
		if got, dErr := readDigest(ctx, img.Tag); dErr == nil && got == declaredDigest {
			return "", true
		}
		// A digest that differs is NOT a verdict on its own: container
		// builds are not bit-reproducible, so a legitimate local rebuild
		// of the declared commit differs here. Fall through to the commit.
	}

	rev, labelled, readErr := readRevision(ctx, img.Tag)
	switch {
	case errors.Is(readErr, errImageAbsent):
		// checkAgentImages owns this failure.
		return "", false
	case readErr != nil:
		return fmt.Sprintf("%s: provenance unreadable (%v)", img.Tag, readErr), false
	case labelled && revisionsMatch(rev, declared.SourceCommit):
		// Same commit. A digest difference here is a LEGITIMATE local
		// rebuild of the declared source — container builds are not
		// bit-reproducible, and warning on it would punish an operator
		// for doing exactly the right thing (design §5.2.1).
		return "", true
	case rec.Release != "" && declared.IsRegistryPinned():
		return compareToRelease(ctx, img.Tag, rec.Release)
	case !labelled:
		return fmt.Sprintf(
			"%s: carries no build-revision label, so it cannot be placed", img.Tag), false
	default:
		return fmt.Sprintf(
			"%s: built from %s but this release declares %s",
			img.Tag, shortRev(rev), shortRev(declared.SourceCommit)), false
	}
}

// compareToRelease judges a published image by the release it says it was
// built for (GitHub #1246). The package cannot name the image's digest, which
// does not exist yet when the package is built, and the image's commit is a
// Community one that never equals the record's.
//
// Equality, never a prefix: "2026.12.7-dirty" is another build. The label is a
// claim by whoever built the image: this tells a current image from an outdated
// one, not an authentic one from a forged one. The release's signed digests do
// that.
func compareToRelease(ctx context.Context, tag, release string) (line string, matched bool) {
	version, labelled, err := realImageLabel(ctx, tag, versionLabel)
	switch {
	case err != nil:
		return fmt.Sprintf("%s: provenance unreadable (%v)", tag, err), false
	case version == release:
		return "", true
	}
	found := "the image is build " + version
	if !labelled {
		found = "the image names no version"
	}
	published := imagemanifest.ReleaseTag(tag, release)
	return fmt.Sprintf("%s: %s but this release is %s. "+
		"Fix: podman pull %s && podman tag %s %s. "+
		"If your uid is not the published image's (uid 1000), rebuild with `make build-agent` instead.",
		tag, found, release, published, published, tag), false
}

// obtainProvenanceSummary reports how this host obtained its images, or "" when
// it has no record to read.
func obtainProvenanceSummary() string {
	rec, err := imagemanifest.LoadObtained(imagemanifest.DefaultObtainedPath())
	if err != nil {
		// Corrupt is worth saying out loud: the host believes it is recording
		// provenance and is not.
		return fmt.Sprintf("Obtain provenance unreadable (%v)", err)
	}
	if len(rec.Images) == 0 {
		return ""
	}
	var pulled, built int
	for _, img := range rec.Images {
		switch img.Method {
		case imagemanifest.MethodPulled:
			pulled++
		case imagemanifest.MethodBuilt:
			built++
		}
	}
	return fmt.Sprintf("Obtained: %d pulled, %d built locally", pulled, built)
}

func provenanceSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " " + s
}

// legacyFreshness is the pre-record behaviour: compare each image's label
// against the running daemon's revision.
//
// It is REACHED ONLY when no release record exists — a source install or a dev
// box — and is preserved verbatim for that case. Every host installed before the
// record shipped lands here, so a change to it is a change to their experience.
func (h *Checker) legacyFreshness(ctx context.Context, daemonRev string) Check {
	prober, readRevision := h.prober(), h.revisionReader()

	// ONE budget covering every registry lookup, not one per image. See
	// freshnessBudget: a host with DNS but no route to the registry is what
	// makes a per-image timeout feel like a hang.
	budgetCtx, cancelBudget := context.WithTimeout(ctx, freshnessBudget)
	defer cancelBudget()

	var f legacyFindings
	for _, img := range imagemanifest.Deployable(prober) {
		rev, labelled, err := readRevision(ctx, img.Tag)
		switch {
		case errors.Is(err, errImageAbsent):
			// checkAgentImages owns this failure. Reporting it here too
			// would say the same thing twice in different words.
			continue
		case err != nil:
			f.unreadable = append(f.unreadable, fmt.Sprintf("%s (%v)", img.Tag, err))
			continue
		}

		// THE TAG RULE (amendment 2026-09-18, E1). A published image's label
		// is a CE commit and the daemon's is an EE one, so comparing them can
		// only ever fail. imagemanifest.Decide already branches on the tag for
		// exactly this reason; this is the freshness check catching up.
		if registryTagged(img.Tag) {
			verdict := h.decideRegistryImage(budgetCtx, img.Tag, daemonRev, rev, labelled)
			switch {
			case verdict.OK:
			case verdict.NotVerified:
				f.notVerified = append(f.notVerified, verdict.Detail)
			default:
				f.indeterminate = append(f.indeterminate, verdict.Detail)
			}
			continue
		}

		switch {
		case !labelled:
			f.unlabelled = append(f.unlabelled, img.Tag)
		case !revisionsMatch(rev, daemonRev):
			f.stale = append(f.stale, fmt.Sprintf("%s: image %s, daemon %s",
				img.Tag, shortRev(rev), shortRev(daemonRev)))
		}
	}

	return f.verdict(daemonRev)
}

// legacyFindings collects legacyFreshness's per-image outcomes by kind.
type legacyFindings struct {
	stale         []string
	unlabelled    []string
	unreadable    []string
	notVerified   []string
	indeterminate []string
}

// verdict reduces the findings to one check, worst kind first.
func (f legacyFindings) verdict(daemonRev string) Check {
	const name = "image_freshness"
	stale, unlabelled, unreadable := f.stale, f.unlabelled, f.unreadable
	notVerified, indeterminate := f.notVerified, f.indeterminate
	sort.Strings(stale)
	sort.Strings(unlabelled)
	sort.Strings(unreadable)
	sort.Strings(notVerified)
	sort.Strings(indeterminate)

	switch {
	case len(indeterminate) > 0:
		// Reported BEFORE not-verified: this one has evidence behind it and an
		// operator decision to make. Both readings are named and no bare pull
		// is printed — pulling fixes a stale pull and destroys a local build,
		// and which of the two this is cannot be recovered by inspection.
		return Check{
			Name:   name,
			Status: "WARNING",
			Message: fmt.Sprintf("%d image(s) are not the build the registry serves, and the reason "+
				"is not recoverable by inspection. Read the per-image line before acting: the "+
				"right command differs between the two cases and one of them is destructive.",
				len(indeterminate)),
			Items: append(indeterminate, notVerified...),
		}
	case len(stale) > 0:
		return Check{
			Name:   name,
			Status: "WARNING",
			Message: fmt.Sprintf("%d image(s) were built from a different commit than this daemon. "+
				"Agent-side code ships INSIDE these images, so a release that changed both "+
				"the daemon and an image is only half-applied here. Fix: "+
				"`deployments/podman/vornik-update.sh --force` (rebuilds what drifted).", len(stale)),
			Items: stale,
		}
	case len(unreadable) > 0:
		return Check{
			Name:    name,
			Status:  "WARNING",
			Message: "could not read image provenance; freshness is unverified",
			Items:   unreadable,
		}
	case len(unlabelled) > 0:
		return Check{
			Name:   name,
			Status: "WARNING",
			Message: fmt.Sprintf("%d image(s) carry no build-revision label, so their freshness "+
				"cannot be verified. They predate provenance labelling; rebuild them to make "+
				"drift detectable.", len(unlabelled)),
			Items: unlabelled,
		}
	case len(notVerified) > 0:
		// A couldn't-check, reported as one and carrying NO remedy. The §4
		// harm in the defect this replaced was never the warning line — it was
		// that the line told an operator to run `vornik-update.sh --force`,
		// which rebuilt seven images to fix nothing. An air-gapped host sees
		// this permanently, and that is honest: E2a already resolved every
		// locally-built image offline, so what remains here was genuinely
		// pulled and genuinely cannot be checked without the registry.
		return Check{
			Name:   name,
			Status: "WARNING",
			Message: fmt.Sprintf("%d published image(s) NOT VERIFIED — the registry could not be "+
				"consulted, so their freshness was not established. This is not a statement that "+
				"they are stale, and there is nothing to run: the per-image line says which of "+
				"registry-unreachable, skopeo-absent or budget-exhausted applied.", len(notVerified)),
			Items: notVerified,
		}
	default:
		return Check{
			Name:    name,
			Status:  "OK",
			Message: fmt.Sprintf("deployment images match the running daemon (%s)", shortRev(daemonRev)),
		}
	}
}

// loadRecord loads the release image record through its seam.
func (h *Checker) loadRecord() (*imagemanifest.ReleaseRecord, error) {
	if h.imageRecordFunc != nil {
		return h.imageRecordFunc()
	}
	return imagemanifest.LoadReleaseRecord(imagemanifest.RecordPath)
}

// prober resolves manifest conditions through its seam, defaulting to the host.
func (h *Checker) prober() imagemanifest.Prober {
	if h.imageProber != nil {
		return h.imageProber
	}
	return hostprobe.HostProber{}
}

// revisionReader reads an image's build-revision label through its seam.
func (h *Checker) revisionReader() func(ctx context.Context, image string) (string, bool, error) {
	if h.imageRevisionFunc != nil {
		return h.imageRevisionFunc
	}
	return realImageRevision
}

// digestReader reads an image's manifest digest through its seam.
func (h *Checker) digestReader() func(ctx context.Context, image string) (string, error) {
	if h.imageDigestFunc != nil {
		return h.imageDigestFunc
	}
	return realImageDigest
}

// resolveDaemonRevision returns the commit the DAEMON was built from, as its
// doctor report stated it. It never falls back to this process's own build:
// the check runs in vornikctl, whose revision may differ from the daemon's.
func (h *Checker) resolveDaemonRevision() (string, bool) {
	if h.daemonRevisionFunc != nil {
		return h.daemonRevisionFunc()
	}
	return "", false
}

// shortRev trims a commit sha for display without losing identifiability.
func shortRev(rev string) string {
	const short = 12
	if len(rev) > short {
		return rev[:short]
	}
	return rev
}

// revisionsMatch reports whether an image label and the daemon's revision name
// the same commit.
//
// They arrive in DIFFERENT SHAPES and a plain `!=` is wrong. The image label
// is a full 40-character SHA written by the build; the daemon's comes from
// version.BuildRevision, which truncates to git's 12-character short form and
// may append "-dirty". Comparing them directly made this check impossible to
// pass — it fired on a host where the daemon and every image had just been
// built from the same commit, and rendered the finding as
// "image e2c94d1a47bf, daemon e2c94d1a47bf" because the message shortens both
// for display. Two identical strings, reported as a difference.
//
// A control that always alarms is a control that gets ignored, which is worse
// than not having it: this check is what the packaged-EE image work (closed
// 2026-09-02, 23deeea71) relies on to make a half-applied release visible.
//
// Prefix comparison, not equality, because the shorter form is by construction
// a prefix of the longer. The dirty marker is stripped first — a dirty daemon
// build is a real thing to report, but it is not a DIFFERENT COMMIT, and the
// operator's fix differs (commit your tree vs rebuild the image).
func revisionsMatch(imageRev, daemonRev string) bool {
	image := strings.TrimSuffix(imageRev, dirtySuffix)
	daemon := strings.TrimSuffix(daemonRev, dirtySuffix)
	if image == "" || daemon == "" {
		return false
	}
	// Whichever is shorter must be a prefix of the other. Requiring a minimum
	// length keeps a truncated-to-nothing value from matching everything.
	shorter, longer := image, daemon
	if len(longer) < len(shorter) {
		shorter, longer = longer, shorter
	}
	if len(shorter) < minRevisionMatchLen {
		return false
	}
	return strings.HasPrefix(longer, shorter)
}

const (
	// dirtySuffix marks a build from a modified worktree. See
	// resolveDaemonRevision, which appends it.
	dirtySuffix = "-dirty"
	// minRevisionMatchLen is the shortest prefix we will accept as identifying
	// a commit. Git's short form is 12; anything shorter is not evidence.
	minRevisionMatchLen = 12
)
