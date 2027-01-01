package hostdoctor

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentimage"
	"vornik.io/vornik/internal/imagemanifest"
)

type fixStore map[string]agentimage.Image

func (s fixStore) Inspect(_ context.Context, ref string) (agentimage.Image, error) {
	return s[ref], nil
}
func (s fixStore) Pull(_ context.Context, ref string) error {
	s[ref] = agentimage.Image{Present: true, Version: "2027.1.0", Digests: []string{"sha256:ab"}}
	return nil
}
func (s fixStore) Tag(_ context.Context, source, target string) error {
	for _, img := range s {
		if img.ID != "" && img.ID == source {
			s[target] = img
			return nil
		}
	}
	s[target] = s[source]
	return nil
}

func fixer(daemon ImageFix, store fixStore, rec *imagemanifest.ReleaseRecord) *Checker {
	h := New("", "", "c7c80cb370000000000000000000000000000000").WithImageFix(daemon)
	h.hostIdentityFunc = func() (int, int, bool) { return 1001, 1001, true }
	h.imageStore = store
	h.signedDigests = func(_ context.Context, release, _ string) (string, error) {
		if release != "2027.1.0" {
			return "", errors.New("asked for " + release)
		}
		return "sha256:ab", nil
	}
	h.imageRecordFunc = func() (*imagemanifest.ReleaseRecord, error) {
		if rec == nil {
			return nil, imagemanifest.ErrRecordAbsent
		}
		return rec, nil
	}
	return h
}

// GitHub #1291: `doctor --fix` pulls the release's agent image by digest.
func TestFixAgentImage(t *testing.T) {
	me, other := 1001, 0
	october := agentimage.Image{Present: true, ID: "0c70be4", Version: "main-5712c85d531a"}
	rec := &imagemanifest.ReleaseRecord{Release: "2027.1.0"}
	for name, c := range map[string]struct {
		daemon ImageFix
		image  agentimage.Image
		rec    *imagemanifest.ReleaseRecord
		did    bool
		says   string
	}{
		"an old agent, packaged":       {ImageFix{Version: "2027.1.0", UID: &me}, october, rec, true, "kept as"},
		"an old agent, from source":    {ImageFix{Version: "2027.1.0", UID: &me}, october, nil, true, "sha256:ab"},
		"no agent":                     {ImageFix{Version: "2027.1.0", UID: &me}, agentimage.Image{}, rec, true, "sha256:ab"},
		"a local build":                {ImageFix{Version: "2027.1.0", UID: &me}, agentimage.Image{Present: true, ID: "10ca1", Version: "x"}, rec, true, "kept as"},
		"built from this release":      {ImageFix{Version: "2027.1.0", UID: &me}, agentimage.Image{Present: true, Revision: "c7c80cb370000000000000000000000000000000"}, nil, false, "already"},
		"a development daemon":         {ImageFix{Version: "2026.12.6-326-g97570", UID: &me}, october, nil, false, "make build-agent"},
		"the daemon runs as another":   {ImageFix{Version: "2027.1.0", UID: &other}, october, rec, false, "runuser -u root -- env -C / XDG_RUNTIME_DIR=/run/user/0"},
		"an older daemon":              {ImageFix{Version: "2027.1.0"}, october, rec, false, "does not say"},
		"upgraded, not restarted yet":  {ImageFix{Version: "2026.12.7", UID: &me}, october, rec, false, "restart the daemon"},
		"nothing published for it yet": {ImageFix{Version: "2027.1.1", UID: &me}, october, nil, false, "asked for 2027.1.1"},
	} {
		store := fixStore{agentimage.Latest: c.image}
		did, note := fixer(c.daemon, store, c.rec).fixAgentImage(context.Background())
		require.Equal(t, c.did, did, name)
		require.Contains(t, note, c.says, name)
		if c.did {
			require.Equal(t, "2027.1.0", store[agentimage.Latest].Version, name)
		} else {
			require.Equal(t, c.image, store[agentimage.Latest], name)
		}
	}
}

func TestFreshImages_ReportsTheRepair(t *testing.T) {
	me := 1001
	h := fixer(ImageFix{Version: "2027.1.0", UID: &me}, fixStore{agentimage.Latest: {Present: true, ID: "2612", Version: "2026.12.7"}}, nil)
	h.daemonRevisionFunc = func() (string, bool) { return "", false }
	got := h.freshImages(context.Background())
	require.Equal(t, 1, got.Fixed)
	require.Contains(t, got.Items[0], "--fix: installed the agent image")
	h.imageFix = nil
	require.Zero(t, h.freshImages(context.Background()).Fixed, "without --fix nothing is changed")
}

// A --fix that changed nothing says so, also when the check itself finds
// nothing wrong: the package check of 2026-12-24 ran it as root on a host whose
// daemon runs as vornik, and doctor printed only OK.
func TestFreshImages_SaysWhyNothingWasRepaired(t *testing.T) {
	daemonUser := 995
	h := fixer(ImageFix{Version: "2027.1.0", UID: &daemonUser}, fixStore{}, nil)
	h.daemonRevisionFunc = func() (string, bool) { return "", false }
	got := h.freshImages(context.Background())
	require.Equal(t, "OK", got.Status)
	require.Zero(t, got.Fixed)
	require.NotEmpty(t, got.Items)
	require.Contains(t, got.Items[0], "--fix: the agent image was not touched: the daemon runs as")
}
