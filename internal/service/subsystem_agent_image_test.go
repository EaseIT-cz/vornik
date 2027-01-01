package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentimage"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/imagemanifest"
)

type imageStore map[string]agentimage.Image

func (s imageStore) Inspect(_ context.Context, ref string) (agentimage.Image, error) {
	return s[ref], nil
}
func (s imageStore) Pull(_ context.Context, ref string) error {
	s[ref] = agentimage.Image{Present: true, Version: "2027.1.0", Digests: []string{"sha256:ab"}}
	return nil
}
func (s imageStore) Tag(_ context.Context, source, target string) error {
	for _, img := range s {
		if img.ID != "" && img.ID == source {
			s[target] = img
			return nil
		}
	}
	s[target] = s[source]
	return nil
}

// GitHub #1291: an upgraded daemon kept running agents of October. The signed
// file comes after the package, so the first try fails and the second works.
func TestAgentImageCheck_ReplacesAnOldAgentOnceItsReleaseIsSigned(t *testing.T) {
	store := imageStore{agentimage.Latest: {Present: true, ID: "0c70be4", Version: "main-5712c85d531a"}}
	tries := 0
	a := &agentImageCheck{
		release: agentimage.Release{Name: "2027.1.0"}, store: store, retry: time.Millisecond,
		digests: func(context.Context, string, string) (string, error) {
			if tries++; tries == 1 {
				return "", agentimage.ErrNotPublished
			}
			return "sha256:ab", nil
		},
	}
	require.True(t, a.Status().At.IsZero())
	var seen []api.AgentImageStatus
	a.run(context.Background(), func(st api.AgentImageStatus) { seen = append(seen, st) })
	require.Len(t, seen, 2)
	require.ErrorIs(t, seen[0].Err, agentimage.ErrNotPublished)
	require.Equal(t, "sha256:ab", a.Status().Result.Installed)
	require.Equal(t, "2027.1.0", store[agentimage.Latest].Version)
	require.Equal(t, "main-5712c85d531a", store[agentimage.Previous].Version)
}

func TestAgentImageCheck_OffReportsOnceAndAsksNobody(t *testing.T) {
	a := &agentImageCheck{
		release: agentimage.Release{Name: "2027.1.0"}, off: true, retry: time.Hour,
		store:   imageStore{agentimage.Latest: {Present: true, ID: "2612", Version: "2026.12.7"}},
		digests: func(context.Context, string, string) (string, error) { return "", errors.New("asked") },
	}
	a.run(context.Background(), func(api.AgentImageStatus) {})
	require.NoError(t, a.Status().Err)
	require.Equal(t, agentimage.Outdated, a.Status().Result.Verdict)
}

func TestAgentImageCheck_StopsWithTheDaemon(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &agentImageCheck{
		release: agentimage.Release{Name: "2027.1.0"}, retry: time.Hour, store: imageStore{},
		digests: func(context.Context, string, string) (string, error) { return "", errors.New("offline") },
	}
	finished := make(chan struct{})
	go func() { a.run(ctx, func(api.AgentImageStatus) { cancel() }); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the check outlived the daemon")
	}
}

// Run sets the container's version after the container is built: a release read
// any earlier is always "no release", and the check would never run.
func TestAgentImageSubsystem_ReadsTheReleaseWhenItStarts(t *testing.T) {
	store := imageStore{agentimage.Latest: {Present: true, ID: "0c70be4", Version: "main-5712c85d531a"}}
	c := &Container{agentImage: &agentImageCheck{
		store: store, retry: time.Hour,
		digests: func(context.Context, string, string) (string, error) { return "sha256:ab", nil },
	}}
	c.imageRecord = func() (*imagemanifest.ReleaseRecord, error) {
		return &imagemanifest.ReleaseRecord{Release: "2027.1.0"}, nil
	}
	s := NewAgentImageSubsystem()
	require.NoError(t, s.Build(&BuildDeps{Container: c}))
	c.SetVersion("2027.1.0")
	require.NoError(t, s.Start(context.WithValue(context.Background(), ctxContainerKey{}, c)))
	require.Eventually(t, func() bool { return c.agentImage.Status().Result.Installed != "" },
		5*time.Second, time.Millisecond, "the old agent image was not replaced")
}

func TestAgentImageCheck_NoPackagedRelease(t *testing.T) {
	for name, load := range map[string]func() (*imagemanifest.ReleaseRecord, error){
		"no package": func() (*imagemanifest.ReleaseRecord, error) { return nil, imagemanifest.ErrRecordAbsent },
		//nolint:unparam // the map's one signature
		"not restarted": func() (*imagemanifest.ReleaseRecord, error) {
			return &imagemanifest.ReleaseRecord{Release: "2027.1.1"}, nil
		},
		"corrupt": func() (*imagemanifest.ReleaseRecord, error) { return nil, errors.New("corrupt") },
	} {
		a := &agentImageCheck{}
		require.False(t, a.setRelease(load, "2027.1.0", zerolog.Nop()), name)
		require.Equal(t, name == "corrupt", a.Status().Err != nil, name)
		require.False(t, a.Status().At.IsZero(), name)
	}
}
