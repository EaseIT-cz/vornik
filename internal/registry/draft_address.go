package registry

import (
	"encoding/json"
	"net/url"

	"vornik.io/vornik/internal/persistence"
)

// DraftAddress is the pull request a run opened, or "". Only a step that the
// run's own snapshot names as the daemon's forge.open_change_request counts: an
// agent can write the same field in its result.
func DraftAddress(run *persistence.Execution) string {
	address, _ := OpenedDraft(run)
	return address
}

// OpenedDraft is DraftAddress, and whether the run's workflow has a step that
// opens one and did not: a run that ended well then decided against it.
func OpenedDraft(run *persistence.Execution) (address string, could bool) {
	draft, could := DraftOf(run)
	if u, err := url.Parse(draft.URL); err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil {
		return draft.URL, true
	}
	return "", could // also when it was opened at an address the page does not link to
}

// Draft is what the daemon's step stored of the draft a run published to.
type Draft struct {
	URL, Branch string
	SHA         string // the commit it pushed
	Updated     bool   // the draft existed; the run added commits to it (GitHub #1344)
}

// DraftOf is the draft a run opened or added to, zero when it did not. could:
// the run's workflow has the step and it published nothing.
func DraftOf(run *persistence.Execution) (draft Draft, could bool) {
	if run == nil {
		return Draft{}, false
	}
	var wf struct {
		Steps map[string]struct{ Type, Handler string }
	}
	var state struct {
		StepResults map[string]json.RawMessage `json:"stepResults"`
	}
	if json.Unmarshal(run.WorkflowSnapshot, &wf) != nil || json.Unmarshal(run.StateSnapshot, &state) != nil {
		return Draft{}, false
	}
	for id, step := range wf.Steps {
		if step.Type != "system" || step.Handler != "forge.open_change_request" {
			continue
		}
		var res struct {
			URL    string `json:"cr_url"`
			Branch string `json:"branch"`
			SHA    string `json:"sha"`
			State  string `json:"state"`
		}
		if json.Unmarshal(state.StepResults[id], &res) != nil || (res.State != "opened" && res.State != "updated") {
			could = true
			continue
		}
		return Draft{URL: res.URL, Branch: res.Branch, SHA: res.SHA, Updated: res.State == "updated"}, false
	}
	return Draft{}, could
}
