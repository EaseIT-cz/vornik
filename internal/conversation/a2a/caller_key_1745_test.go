package a2a

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/persistence"
)

type keyedTask1745 struct{ key *string }

func (l keyedTask1745) Get(context.Context, string) (*persistence.Task, error) {
	return &persistence.Task{ID: "demo-task", ProjectID: "demo", WorkflowID: researchWorkflow(),
		CreatedByAPIKeyID: l.key, Status: persistence.TaskStatusCompleted}, nil
}

// GitHub #1745 (audit #1697): the scope of a task was its project and
// workflow, so a second caller of one workflow who knew a task's id read its
// answer and pointed its push notifications at an address of its own.
func TestTaskScope_OnlyTheCallersOwnTask_1745(t *testing.T) {
	first, empty := "akey_first", ""
	const base = "/a2a/v1/agents/demo/research/tasks/demo-task"
	for _, tc := range []struct {
		name    string
		creator *string
		caller  string
		admits  bool
	}{
		{"the key that created it", &first, "akey_first", true},
		{"another key of the workflow", &first, "akey_second", false},
		{"a caller without a key of its own", &first, "", true},
		{"a task without a recorded key", nil, "akey_second", true},
		{"a task with an empty key", &empty, "akey_second", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTestHandler()
			store := newMemPushStore()
			store.m["demo-task"] = persistence.A2APushConfig{TaskID: "demo-task", URL: "https://first.example/hook"}
			h.PushConfigStore = store
			h.LiveSubscriber = &fakeSubscriber{ch: make(chan livepubsub.LiveEvent)}
			wireSSEForTest(t, &SSEDeps{Tasks: keyedTask1745{tc.creator},
				Executions:     fakeExecLookup{exec: &persistence.Execution{ID: "exec-1", TaskID: "demo-task"}},
				Artifacts:      fakeArtifactLister{arts: outputs("result.json")},
				ArtifactOpener: fakeArtifactOpener{content: map[string]string{"a1": `{"answer":"SENTINEL"}`}}})
			do := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				rec := httptest.NewRecorder()
				h.HandleAgentRoute(rec, r.WithContext(ContextWithCallerKey(r.Context(), tc.caller)))
				return rec
			}
			want := http.StatusNotFound
			if tc.admits {
				want = http.StatusOK
			}
			stream := do(http.MethodGet, base, "")
			if stream.Code != want || strings.Contains(stream.Body.String(), "SENTINEL") != tc.admits {
				t.Errorf("stream: %d, want %d\n%s", stream.Code, want, stream.Body.String())
			}
			get := do(http.MethodGet, base+"/pushNotificationConfig", "")
			if get.Code != want || strings.Contains(get.Body.String(), "first.example") != tc.admits {
				t.Errorf("read the push address: %d, want %d\n%s", get.Code, want, get.Body.String())
			}
			set := do(http.MethodPost, base+"/pushNotificationConfig", `{"url":"https://second.example/hook"}`)
			if set.Code != want || (store.m["demo-task"].URL == "https://second.example/hook") != tc.admits {
				t.Errorf("set the push address: %d, want %d, stored %q", set.Code, want, store.m["demo-task"].URL)
			}
		})
	}
}
