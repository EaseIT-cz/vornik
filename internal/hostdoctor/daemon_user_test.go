package hostdoctor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Found at e2e-lane (a package install, 2026-12-26): run as root, as an
// administrator does, doctor examined root's podman and advised
// runtime.run_as_user, although the daemon runs rootless as the user vornik.
func TestRun_SkipsThePodmanOfAnotherUser(t *testing.T) {
	podmanRows := []string{"podman_config", "agent_images", "agent_image_uid", "image_freshness", "sandbox_tools"}
	h := New(t.TempDir(), "", "")
	h.hostIdentityFunc = func() (int, int, bool) { return 0, 0, false }
	h.sandboxProbeFunc = func(context.Context, SandboxEnv) sandboxOutcome { t.Error("probed"); return sandboxOutcome{} }
	daemon := 995
	checks := h.WithDaemonUser(&daemon).WithSandbox(SandboxEnv{}).WithImageFix(ImageFix{UID: &daemon}).Run(context.Background())
	require.Len(t, checks, 7)
	for i, name := range podmanRows {
		require.Equal(t, name, checks[i].Name)
		require.Equal(t, "SKIPPED", checks[i].Status, name)
		require.Contains(t, checks[i].Message, "runuser -u ", name)
		// sudo writes its arguments to the system log: the key goes by name
		// only (GitHub #1586, found by the audit of 2027.1.0).
		require.Contains(t, checks[i].Message, "sudo --preserve-env=VORNIK_API_KEY runuser", name)
		require.NotContains(t, checks[i].Message, "$VORNIK_API_KEY", name)
	}
	require.Contains(t, checks[3].Items[0], "--fix: the agent image was not touched") // the repair still answers
}

// The daemon's own user, or a daemon that does not say: examined as before.
func TestAnotherUsersPodman(t *testing.T) {
	h := New("", "", "")
	h.hostIdentityFunc = func() (int, int, bool) { return 1001, 1001, true }
	require.False(t, h.anotherUsersPodman())
	me := 1001
	require.False(t, h.WithDaemonUser(&me).anotherUsersPodman())
}
