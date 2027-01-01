package agent_test

// The agent keeps what it read until the conversation is large (tool-result
// hygiene design, amendment 2026-12-24; GitHub #1313).
//
// Incident: task_20261224165332_6e02e9ce687b5a27, step review. The requests
// were 14,000 to 45,000 tokens of a 122,880-token window, but every 8th round
// removed all but the last 10 messages. The model read six files about ten
// times each and never wrote its output file.

import (
	"reflect"
	"strings"
	"testing"
)

// trimRun drives the real tool loop until the model has made `rounds` tool
// calls, the n-th answered with size(n) bytes, and returns the requests the model received.
func trimRun(t *testing.T, rounds int, size func(round int) int, env ...string) []fakeReq {
	t.Helper()
	f := &fakeLLM{
		toolCmd:   func(n int) string { return fillCmd(n, size(n)) },
		stopAfter: rounds,
		finals:    []string{budgetFinalJSON},
	}
	runBudgetEntrypoint(t, f, append([]string{"VORNIK_LLM_CONTEXT_SIZE=122880", "VORNIK_LLM_MAX_TOKENS=32768"}, env...)...)
	reqs := f.requests()
	if len(reqs) <= rounds {
		t.Fatalf("%d requests for %d tool rounds", len(reqs), rounds)
	}
	return reqs[:rounds+1]
}

func toolResult(msgs []map[string]any, id string) string {
	for _, m := range msgs {
		if m["role"] == "tool" && m["tool_call_id"] == id {
			s, _ := m["content"].(string)
			return s
		}
	}
	return ""
}

// trimNote is the message left where exchanges were removed.
func trimNote(msgs []map[string]any) string {
	if len(msgs) > 2 && msgs[2]["role"] == "user" {
		s, _ := msgs[2]["content"].(string)
		return s
	}
	return ""
}

func bySize(n int) func(int) int { return func(int) int { return n } }

func TestSmallConversationIsNotTrimmed_1313(t *testing.T) {
	for name, env := range map[string][]string{
		"default":     nil,
		"hygiene off": {"VORNIK_TOOL_RESULT_HYGIENE=0"},
		"not a size":  {"VORNIK_TOOL_TRIM_START_BYTES=lots"},
	} {
		t.Run(name, func(t *testing.T) {
			// Round 1 is over the 12,000 characters at which an old result is cut.
			reqs := trimRun(t, 18, func(n int) int {
				if n == 1 {
					return 13000
				}
				return 500
			}, env...)
			for i, r := range reqs[1:] {
				if got := toolResult(r.msgs, "call_a"); len(got) < 13000 {
					t.Fatalf("request %d has %d characters of the first result, want all 13,000", i+2, len(got))
				}
				before := reqs[i].msgs
				if !reflect.DeepEqual(r.msgs[:len(before)], before) {
					t.Fatalf("request %d does not begin with request %d: a prompt cache reads nothing", i+2, i+1)
				}
			}
		})
	}
}

// A budget counts every input token of every round, so a step that has one
// keeps the early trimming; 0 asks for it.
func TestEarlyTrimmingStaysWhereItIsWanted_1313(t *testing.T) {
	for name, env := range map[string]string{
		"a step budget": "VORNIK_STEP_PROMPT_TOKEN_BUDGET=9000000",
		"start size 0":  "VORNIK_TOOL_TRIM_START_BYTES=0",
	} {
		t.Run(name, func(t *testing.T) {
			reqs := trimRun(t, 9, bySize(500), env)
			if msgs := reqs[8].msgs; toolResult(msgs, "call_a") != "" || trimNote(msgs) == "" {
				t.Fatalf("round 9 was not trimmed: %d messages", len(msgs))
			}
		})
	}
}

func TestLargeOldResultsAreCutAboveTheStartSize_1313(t *testing.T) {
	reqs := trimRun(t, 7, bySize(13000), "VORNIK_TOOL_TRIM_START_BYTES=60000")
	if got := toolResult(reqs[4].msgs, "call_a"); len(got) < 13000 {
		t.Fatalf("cut below the start size: %d characters are left", len(got))
	}
	last := reqs[7].msgs
	if got := toolResult(last, "call_a"); !strings.Contains(got, "[tool result compacted") {
		t.Fatalf("the oldest result is not cut above the start size: %d characters", len(got))
	}
	if got := toolResult(last, "call_g"); len(got) < 13000 {
		t.Fatalf("the newest result was cut to %d characters", len(got))
	}
	if trimNote(last) != "" {
		t.Fatal("exchanges were removed although cutting old results was enough")
	}
}

// Above the start size exchanges go, and the note says which calls they were.
func TestRemovedExchangesAreNamed_1313(t *testing.T) {
	size := bySize(5000) // under 12,000: only removing exchanges helps
	for name, tc := range map[string]struct {
		env []string
		ids bool
	}{
		"with saved results": {nil, true},
		"hygiene off":        {[]string{"VORNIK_TOOL_RESULT_HYGIENE=0"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reqs := trimRun(t, 26, size, append(tc.env, "VORNIK_TOOL_TRIM_START_BYTES=30000")...)
			trims := 0
			for i := 1; i < len(reqs); i++ {
				if len(reqs[i].msgs) < len(reqs[i-1].msgs) {
					trims++
				}
			}
			if trims < 2 || trims > 3 {
				t.Fatalf("%d trims in 26 rounds, want one in eight at most and at least two", trims)
			}
			note := trimNote(reqs[len(reqs)-1].msgs)
			first, later := strings.Index(note, "round-a;"), strings.Index(note, "round-l;")
			if first < 0 || later < 0 || later > first {
				t.Fatalf("the note does not name the calls of both trims, newest first:\n%s", note)
			}
			if got := strings.Contains(note, "[tool_call_id=call_a]"); got != tc.ids {
				t.Fatalf("the id of a saved result in the note: %v, want %v\n%s", got, tc.ids, note)
			}
			if got := strings.Contains(note, "tool_result_read"); got != tc.ids {
				t.Fatalf("the note offers tool_result_read: %v, want %v", got, tc.ids)
			}
		})
	}
}
