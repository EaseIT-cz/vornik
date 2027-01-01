//go:build e2e_journeys

package journeys

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// GitHub #1421, production, 2026-12-26: a mission whose model was gone stood on
// the first page as working, and "carry on" did nothing until the next try.
func TestServicesTheMissionsModelIsDown(t *testing.T) {
	t.Parallel()
	const goal, word = "Keep the bells of the shop polished", "The cloth is there, carry on"
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Config: gate.BeforeTheModel, Scripts: []testbed.Script{{Marker: goal, Final: "The bells shine."}}})
	v := visit(t, w)
	gate.Disturb(func(rw http.ResponseWriter, body string) bool {
		if strings.Contains(body, goal) {
			http.Error(rw, "gone", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	id := w.StartMission(t, testbed.Shop, goal+".")
	failed := func(n int) func(testbed.Mission) bool {
		return func(m testbed.Mission) bool { return m.FailedTurns == n && !m.Running }
	}
	w.WaitMission(t, testbed.Shop, id, failed(1))
	page := "/ui/missions/" + testbed.Shop + "/" + id
	for _, path := range []string{"/ui/", "/ui/missions", page} {
		if status, body := w.Get(t, v.person, path); status != http.StatusOK || !strings.Contains(body, "Its model does not answer") || !strings.Contains(body, "It tries again at ") {
			t.Errorf("%s (HTTP %d) does not say that the mission's model is gone", path, status)
		}
	}

	status, body := w.Post(t, v.person, page+"/say", url.Values{"text": {word}})
	if status >= http.StatusBadRequest {
		t.Fatalf("the message: HTTP %d: %.400s", status, body)
	}
	w.WaitMission(t, testbed.Shop, id, failed(2)) // at once, not after 5 minutes
	gate.Disturb(nil)
	if out := call(t, w, "POST", "/api/v1/projects/"+testbed.Shop+"/missions/"+id+"/say", map[string]any{"text": "And now?"}, nil); !strings.Contains(out, "The mission tries again now.") {
		t.Errorf("the API after a message: %s", out)
	}
	w.WaitMission(t, testbed.Shop, id, failed(0))
	if n := gate.Count(word); n == 0 {
		t.Error("the message was lost with the failed turn")
	}
	if _, body := w.Get(t, v.person, page); strings.Contains(body, "Its model d") {
		t.Error("the page still speaks of a failure")
	}
}
