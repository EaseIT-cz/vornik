package agentuser

import "testing"

// GitHub #1218 (onboarding hardening design D8; found at production
// 2026-12-21: keep-id:uid=1000,gid=1000 was refused at load). One grammar
// for the keep-id namespace, used by the loader, Resolve and the doctor.
func TestParseKeepID_1218(t *testing.T) {
	const daemonUID, daemonGID = 1001, 1001
	ok := map[string][2]int{ // value -> the pair the host user appears as (measured, D8)
		"keep-id":                   {1001, 1001},
		"keep-id:uid=1000,gid=1000": {1000, 1000},
		"keep-id:uid=1234,gid=1234": {1234, 1234},
		"keep-id:gid=1000":          {1001, 1000},
		"keep-id:uid=1000":          {1000, 1001},
		"KEEP-ID:UID=1000":          {1000, 1001},
		"keep-id:gid=7,uid=8":       {8, 7},
		"keep-id:uid=007":           {7, 1001},
		"keep-id:uid=0":             {0, 1001},
		"keep-id:uid=4294967294":    {4294967294, 1001},
	}
	for in, want := range ok {
		o, good := ParseKeepID(in)
		if !good {
			t.Errorf("%q refused", in)
			continue
		}
		if u, g := o.Mapped(daemonUID, daemonGID); u != want[0] || g != want[1] {
			t.Errorf("%q maps the host user to %d:%d, want %d:%d", in, u, g, want[0], want[1])
		}
	}
	// Surrounding space is trimmed, as the loader trims it.
	if o, good := ParseKeepID(" keep-id:gid=7 "); !good || *o.GID != 7 {
		t.Errorf("a padded value was refused or misread")
	}
	for _, in := range []string{"", "host", "private", "keep-id:", "keep-id:uid=abc", "keep-id:uid=1,uid=2",
		"keep-id:size=10", "keep-id:uid=-1", "keep-id:uid=", "keep-id:uid=1,", "keep-idx", "keep-id:uid=99999999999", "keep-id:uid=4294967295"} {
		if _, good := ParseKeepID(in); good {
			t.Errorf("%q accepted", in)
		}
	}
}

// The label row synthesises the pair the namespace maps the daemon to, so an
// empty run_as_user works under keep-id:uid=N (D8 change 3).
func TestResolveLabelRowFollowsTheMapping_1218(t *testing.T) {
	for userns, want := range map[string]string{
		"keep-id":                   "1001:1001",
		"keep-id:uid=1000,gid=1000": "1000:1000",
		"keep-id:gid=1000":          "1001:1000",
	} {
		got, why := Resolve("", userns, true, true, 1001, 1001)
		if why != ReasonLabel || got != want {
			t.Errorf("%s: %q (%s), want %q", userns, got, why, want)
		}
	}
}
