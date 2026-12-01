package hostdoctor

import (
	"strings"
	"testing"
)

// GitHub #934: the INDETERMINATE text offered `podman pull` as one remedy. On a
// host whose uid is not the published image's, that pull broke every sandbox
// tool (2026-11-27). The text now names the uid risk and the local rebuild.
// Found at: production. Regression test at: unit (the message).
func TestImageFreshness_IndeterminateNamesTheUIDRisk_934(t *testing.T) {
	d := indeterminateDetail("ghcr.io/easeit-cz/vornik-agent:latest", "sha256:e787f1be0b98aaaa")
	for _, want := range []string{"INDETERMINATE", "make build-agent", "uid"} {
		if !strings.Contains(d, want) {
			t.Fatalf("the INDETERMINATE text must name %q: %s", want, d)
		}
	}
}
