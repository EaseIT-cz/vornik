package service

import (
	"testing"
)

// GitHub #1108 item 11 (2026.12.3 audit): one connector operation read the
// reloadable renderer several times, so a template reload in the middle
// could evaluate its check and its render against different catalogues.
// Each operation now pins the renderer once. The test swaps the live
// renderer for none at the credential step: the rest of the confirm must
// still run on the renderer it started with. Against the unpinned code the
// confirm panics in approveTools on the nil renderer (checked 2026-12-16).
// Nil is the swap that tells the two apart here: the renders left after
// this step (request_credential, approve_server_tools) do not read the
// catalogue, so a non-nil swap would pass either way.
func TestConnectorConfirm_UsesOneRendererThroughout_1108Item11(t *testing.T) {
	f := newConnectorFixture(t, nil)
	f.svc.connectorStep = func(step string) error {
		if step == connectorStepCredential {
			f.svc.setRenderer(nil) // a reload lands mid-operation
		}
		return nil
	}
	out := f.confirm(f.choice(""), map[string]string{"CALENDAR_TOKEN": credCanary})
	if !out.Installed || out.Failed != "" {
		t.Fatalf("outcome %+v", out)
	}
	if len(out.Checks) != 1 {
		t.Fatalf("checks %+v", out.Checks)
	}
}
