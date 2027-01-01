package api

// GitHub #1701 (audit #1697): one header, X-Vornik-Task-ID or
// X-Vornik-Execution-ID, made a model call leave no usage row and no audit
// row, for any key holder. Only an agent's own key may skip them: the agent
// reports the call itself. Found at: review; observable at the HTTP surface,
// so the test goes through the production router.
// Design: 2026-08-12-ledger-completeness-design.md §13, amendment 2026-12-31.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

func TestLedger1701_AHeaderAloneHidesNothing(t *testing.T) {
	for _, authOn := range []bool{true, false} {
		for _, header := range []string{"X-Vornik-Task-ID", "X-Vornik-Execution-ID"} {
			for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses", "/api/chat", "/api/generate"} {
				r := newModelRig1700(t, authOn, nil)
				laptop := r.mint(t, "laptop", "operator")
				require.Equal(t, 200, r.call(path, laptop, map[string]string{header: "x"}).Code)
				require.Eventually(t, func() bool { return len(r.usageRows()) == 1 && len(r.audit.snapshot()) == 1 },
					5*time.Second, 5*time.Millisecond, "SECURITY: %s with %s left no record (auth %v)", path, header, authOn)
			}
		}
	}
}

// The agent's own call is still recorded once, by the agent's report.
func TestLedger1701_TheAgentsOwnCallIsNotRecordedTwice(t *testing.T) {
	for _, authOn := range []bool{true, false} {
		r := newModelRig1700(t, authOn, nil)
		agent := r.mint(t, persistence.TaskKeyNamePrefix+"t1", executorKeyCreator)
		require.Equal(t, 200, r.call("/v1/chat/completions", agent, map[string]string{"X-Vornik-Task-ID": "t1"}).Code)
		// The same agent key with no task header is recorded: this is what
		// shows that the first call was skipped, not late.
		require.Equal(t, 200, r.call("/v1/chat/completions", agent, nil).Code)
		require.Eventually(t, func() bool { return len(r.usageRows()) > 0 && len(r.audit.snapshot()) > 0 }, 5*time.Second, 5*time.Millisecond)
		time.Sleep(50 * time.Millisecond)
		require.Len(t, r.usageRows(), 1, "auth %v", authOn)
		require.Len(t, r.audit.snapshot(), 1, "auth %v", authOn)
	}
}
