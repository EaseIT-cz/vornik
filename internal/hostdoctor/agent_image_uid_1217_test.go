package hostdoctor

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// GitHub #1217 (onboarding-hardening design D7; found at production,
// 2026-12-21): a package install, rootless podman as uid 989, with
// runtime.run_as_user set to 1000:1000. Every agent step failed with
// "contract mount unusable: cannot read /app/input/task.json (running as
// uid:gid 1000:1000)", and agent_image_uid said OK.
// Lower because: the failure needs a real rootless podman; the doctor's
// verdict is decided from config and the host identity, which are injected.
func TestAgentImageUID1217_KeepIDWithAnotherUID(t *testing.T) {
	h := d5Checker(t, &d5Calls{})
	h.runAsUser = "1000:1000"
	wantStatus(t, h.checkAgentImageUID(context.Background()), "ERROR",
		"run_as_user 1000:1000", "uid "+strconv.Itoa(d5UID), "0700", "leave runtime.run_as_user empty", "restart")
}

// The default namespace and private: the fix is keep-id, not another uid
// (design review 6847 F2).
func TestAgentImageUID1217_DefaultAndPrivateNamespaceSayKeepID(t *testing.T) {
	for _, userns := range []string{"", "private"} {
		h := d5Checker(t, &d5Calls{})
		h.usernsMode = userns
		h.runAsUser = "1000:1000"
		wantStatus(t, h.checkAgentImageUID(context.Background()), "ERROR",
			"run_as_user 1000:1000", "set runtime.userns_mode to keep-id")
	}
}

// keep-id:uid=N maps container uid N onto the daemon: N is right, anything
// else is not (design review 6847 F1).
func TestAgentImageUID1217_KeepIDWithAMappedUID(t *testing.T) {
	h := d5Checker(t, &d5Calls{})
	h.usernsMode = "keep-id:uid=1000,gid=1000"
	h.runAsUser = "1000:1000"
	if got := h.checkAgentImageUID(context.Background()); got.Status == "ERROR" {
		t.Errorf("keep-id:uid=1000 with run_as_user 1000: %s %q, want no D7 ERROR", got.Status, got.Message)
	}
	h = d5Checker(t, &d5Calls{})
	h.usernsMode = "keep-id:uid=1000,gid=1000"
	h.runAsUser = "1001:1001"
	got := h.checkAgentImageUID(context.Background())
	// Since #1218 (D8) an empty run_as_user gets the mapped pair, so the
	// fix offers it too.
	wantStatus(t, got, "ERROR", "uid 1000", "set it to 1000", "leave runtime.run_as_user empty (1000:1000 is used)")
}

// Namespaces no one has measured are not judged (re-review 0406 B2), nor is a
// keep-id:uid= that does not parse (M2).
func TestAgentImageUID1217_UnjudgedNamespaces(t *testing.T) {
	for _, userns := range []string{"auto", "container:abc", "ns:/proc/1/ns/user", "keep-id:uid=x"} {
		h := d5Checker(t, &d5Calls{})
		h.usernsMode = userns
		h.runAsUser = "1000:1000"
		if got := h.checkAgentImageUID(context.Background()); got.Status == "ERROR" && strings.Contains(got.Message, "run_as_user 1000:1000") {
			t.Errorf("userns %q: a D7 ERROR on an unmeasured namespace: %q", userns, got.Message)
		}
	}
}

func TestAgentImageUID1217_WhereTheRuleDoesNotApply(t *testing.T) {
	// The daemon's own uid, configured: OK, as before.
	h := d5Checker(t, &d5Calls{})
	h.runAsUser = "1001:1001"
	wantStatus(t, h.checkAgentImageUID(context.Background()), "OK", "configured")

	// A name that resolves to a uid is judged by that uid ("root" is 0 here).
	h = d5Checker(t, &d5Calls{})
	h.runAsUser = "root:root"
	wantStatus(t, h.checkAgentImageUID(context.Background()), "ERROR", "run_as_user root:root")

	// userns_mode host: a real host uid; the rule does not judge it.
	h = d5Checker(t, &d5Calls{})
	h.usernsMode = "host"
	h.runAsUser = "1000:1000"
	if got := h.checkAgentImageUID(context.Background()); got.Status == "ERROR" {
		t.Errorf("userns host: %s %q, want no D7 ERROR", got.Status, got.Message)
	}

	// Rootful podman: run_as_user is the lever there.
	h = d5Checker(t, &d5Calls{})
	h.hostIdentityFunc = func() (int, int, bool) { return d5UID, d5GID, false }
	h.runAsUser = "1000:1000"
	if got := h.checkAgentImageUID(context.Background()); got.Status == "ERROR" {
		t.Errorf("rootful: %s %q, want no D7 ERROR", got.Status, got.Message)
	}
}
