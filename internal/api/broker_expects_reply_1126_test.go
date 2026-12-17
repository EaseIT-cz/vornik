package api

// GitHub #1126 (broker design, amendment 2026-12-15): catalog lists
// expects_reply for a broker workflow that declares it; result's egress
// block always carries it, even when the document is withheld.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

func expectsReplyWorkflow1126(expects bool) *registry.Workflow {
	return &registry.Workflow{ID: "ns--p--ask", Broker: &registry.WorkflowBroker{
		Egress: registry.BrokerEgress{Output: "result.json", Schema: map[string]any{"type": "object"}, ExpectsReply: expects}}}
}

func TestBrokerResult1126_EgressCarriesExpectsReply(t *testing.T) {
	srv := &Server{logger: zerolog.Nop()}
	failed := &persistence.Task{ID: "t1", Status: persistence.TaskStatusFailed, UpdatedAt: time.Now()}
	for _, want := range []bool{true, false} {
		text, err := srv.companionBrokerResult(context.Background(), failed, expectsReplyWorkflow1126(want))
		require.NoError(t, err)
		var out struct {
			Egress map[string]any `json:"egress"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &out), text)
		assert.Equal(t, want, out.Egress["expects_reply"], "a withheld document still carries the flag")
	}
	text, err := srv.companionBrokerResult(context.Background(), failed, nil)
	require.NoError(t, err)
	assert.True(t, strings.Contains(text, `"expects_reply": false`), "no workflow: false\n%s", text)
}

func TestCatalog1126_ListsExpectsReplyOnlyWhenSet(t *testing.T) {
	reg := seedBrokerRegistry(t)
	srv := &Server{logger: zerolog.Nop(), projectRegistry: reg}
	wf := reg.GetWorkflow("mail-digest")
	require.NotNil(t, wf)
	entry := srv.catalogEntry(context.Background(), "broker-acme", nil, "mail-digest")
	assert.NotContains(t, entry, "expects_reply", "absent means false")
	wf.Broker.Egress.ExpectsReply = true
	entry = srv.catalogEntry(context.Background(), "broker-acme", nil, "mail-digest")
	assert.Equal(t, true, entry["expects_reply"])
}
