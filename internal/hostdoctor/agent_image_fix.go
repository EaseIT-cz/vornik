package hostdoctor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentimage"
	"vornik.io/vornik/internal/imagemanifest"
	"vornik.io/vornik/internal/netguard"
)

// ImageFix is what `vornikctl doctor --fix` knows about the daemon whose agent
// image it repairs (GitHub #1291).
type ImageFix struct {
	Version string        // the daemon's build version
	UID     *int          // the daemon's user; nil when the daemon did not say
	Timeout time.Duration // for the download; runtime.image_timeout
}

const defaultImageFixTimeout = 15 * time.Minute

// WithImageFix makes checkImageFreshness put the release's agent image in
// place before it reports.
func (h *Checker) WithImageFix(f ImageFix) *Checker {
	h.imageFix = &f
	return h
}

// freshImages is checkImageFreshness, after the repair when one was asked for.
func (h *Checker) freshImages(ctx context.Context) Check {
	if h.imageFix == nil {
		return h.checkImageFreshness(ctx)
	}
	did, note := h.fixAgentImage(ctx)
	check := h.checkImageFreshness(ctx)
	if did {
		check.Fixed = 1
	}
	// Always, also beside an OK: a repair that did not run must not look like one
	// that had nothing to do.
	check.Items = append([]string{"--fix: " + note}, check.Items...)
	return check
}

// fixAgentImage installs the image that the daemon's release signed. The note
// says what was done, or why nothing was.
func (h *Checker) fixAgentImage(ctx context.Context) (did bool, note string) {
	uid, _, _ := h.identity()
	if h.imageFix.UID == nil {
		return false, "the agent image was not touched: this daemon does not say which user runs it, and each user has their own images"
	}
	if want := *h.imageFix.UID; want != uid {
		return false, fmt.Sprintf("the agent image was not touched: the daemon runs as %s, whose images only that user can change. Run `%s`", userName(want), doctorAs(want, "vornikctl doctor --fix"))
	}
	rel, err := h.fixRelease()
	if err != nil {
		return false, "the agent image was not touched: " + err.Error()
	}
	if !agentimage.IsRelease(rel.Name) {
		return false, fmt.Sprintf("the agent image was not touched: the daemon is build %q, not a release, so no published image belongs to it. Build it with `make build-agent`", h.imageFix.Version)
	}
	store, digests := h.imageStore, h.signedDigests
	if store == nil {
		timeout := h.imageFix.Timeout
		if timeout <= 0 {
			timeout = defaultImageFixTimeout
		}
		store = podmanStore{timeout}
	}
	if digests == nil {
		digests = agentimage.SignedDigests(netguard.NewGuardedClient(30*time.Second), agentimage.ReleasesURL)
	}
	res, err := agentimage.Ensure(ctx, rel, store, digests, agentimage.Force)
	switch {
	case err != nil:
		return false, "the agent image was not changed: " + err.Error()
	case res.Installed == "" && res.Unverified != "":
		return false, "the agent image names the right release, but was not compared with the signed digest: " + res.Unverified
	case res.Installed == "":
		return false, "the agent image is already release " + rel.Name + "'s. --fix fetches no other image: the others are built on this host"
	case res.Found.Present:
		return true, fmt.Sprintf("installed the agent image that release %s signed, %s. The old one is kept as %s", rel.Name, res.Installed, agentimage.Previous)
	default:
		return true, fmt.Sprintf("installed the agent image that release %s signed, %s", rel.Name, res.Installed)
	}
}

// fixRelease is the package's release, or without a package the daemon's own
// version.
func (h *Checker) fixRelease() (agentimage.Release, error) {
	rec, err := h.loadRecord()
	if errors.Is(err, imagemanifest.ErrRecordAbsent) {
		rev, _ := h.resolveDaemonRevision()
		return agentimage.Release{Name: h.imageFix.Version, Commit: rev}, nil
	}
	if err != nil {
		return agentimage.Release{}, err
	}
	if rel, ok := agentimage.PackagedRelease(rec, h.imageFix.Version); ok {
		return rel, nil
	}
	return agentimage.Release{}, fmt.Errorf("the installed package is release %q and the running daemon is %q: restart the daemon, then run --fix again", rec.Release, h.imageFix.Version)
}

// doctorAs is the command that runs doctor as the daemon's user. -C /: podman
// fails in a directory that this user cannot enter, such as the home of the
// person who runs it. The key goes by name: sudo logs its arguments.
func doctorAs(uid int, command string) string {
	return fmt.Sprintf(`sudo --preserve-env=VORNIK_API_KEY runuser -u %s -- env -C / XDG_RUNTIME_DIR=/run/user/%d %s`, userName(uid), uid, command)
}

func userName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		return u.Username
	}
	return "uid " + strconv.Itoa(uid)
}

// podmanStore is the image store of the user doctor runs as.
type podmanStore struct{ pullTimeout time.Duration }

func (p podmanStore) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "podman", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("podman %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (p podmanStore) Inspect(ctx context.Context, ref string) (agentimage.Image, error) {
	if _, err := p.run(ctx, 10*time.Second, "image", "exists", ref); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 { // 1: absent; 125: podman failed
			return agentimage.Image{}, nil
		}
		return agentimage.Image{}, err
	}
	out, err := p.run(ctx, 10*time.Second, "image", "inspect", "--format", agentimage.InspectFormat, ref)
	if err != nil {
		return agentimage.Image{}, err
	}
	return agentimage.Parse([]byte(out))
}

func (p podmanStore) Pull(ctx context.Context, ref string) error {
	_, err := p.run(ctx, p.pullTimeout, "pull", "--quiet", ref)
	return err
}

func (p podmanStore) Tag(ctx context.Context, source, target string) error {
	_, err := p.run(ctx, 30*time.Second, "tag", source, target)
	return err
}
