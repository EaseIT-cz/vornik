package hostdoctor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentimage"
	"vornik.io/vornik/internal/imagemanifest"
)

// GitHub #1291 with real podman, the published images of two releases and the
// file 2026.12.7 signed. It downloads about 0.6 GB, so it runs only when asked:
//
//	CONTAINERS_STORAGE_CONF=<a storage.conf with its own graphroot> \
//	VORNIK_TEST_AGENT_IMAGE_PODMAN=1 go test ./internal/hostdoctor -run RealPodman
//
// The store must hold release 2026.12.6 as ghcr.io/easeit-cz/vornik-agent:latest.
func TestFixAgentImage_RealPodman(t *testing.T) {
	if os.Getenv("VORNIK_TEST_AGENT_IMAGE_PODMAN") == "" || os.Getenv("CONTAINERS_STORAGE_CONF") == "" {
		t.Skip("set VORNIK_TEST_AGENT_IMAGE_PODMAN and CONTAINERS_STORAGE_CONF to run it in a separate image store")
	}
	srv := httptest.NewServer(http.StripPrefix("/2026.12.7/vornik-agent-digests", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "../agentimage/testdata/2026.12.7"+r.URL.Path)
	})))
	defer srv.Close()
	ctx, uid := context.Background(), os.Getuid()
	h := New("", "", "").WithImageFix(ImageFix{Version: "2026.12.7", UID: &uid})
	h.signedDigests = agentimage.SignedDigests(srv.Client(), srv.URL)
	h.imageRecordFunc = func() (*imagemanifest.ReleaseRecord, error) { return nil, imagemanifest.ErrRecordAbsent }
	store := podmanStore{15 * time.Minute}
	before, err := store.Inspect(ctx, agentimage.Latest)
	require.NoError(t, err)
	require.Equal(t, "2026.12.6", before.Version)

	did, note := h.fixAgentImage(ctx)
	t.Log(note)
	require.True(t, did, note)
	after, err := store.Inspect(ctx, agentimage.Latest)
	require.NoError(t, err)
	require.Equal(t, "2026.12.7", after.Version)
	old, err := store.Inspect(ctx, agentimage.Previous)
	require.NoError(t, err)
	require.Equal(t, "2026.12.6", old.Version)

	did, note = h.fixAgentImage(ctx)
	require.False(t, did)
	require.Contains(t, note, "already")
	missing, err := store.Inspect(ctx, agentimage.Latest+"-absent")
	require.NoError(t, err)
	require.False(t, missing.Present)
}
