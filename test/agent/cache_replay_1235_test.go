package agent_test

// How much of each request a provider's prompt cache can reuse in a long tool
// loop (GitHub #1235; tool-result hygiene design, amendment 2026-12-25). The
// real entrypoint runs against the scripted model of this package. A provider
// reuses what a request has in common with the one before it, from the start:
// tool definitions, then messages. Tokens are bytes / 3, the agent's estimate.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type cacheReplay struct{ sent, kept, peak int }

// replayCache runs one tool round per entry of sizes, each answered with that
// many bytes, and adds up the requests that offer tools.
func replayCache(t *testing.T, sizes []int, env ...string) cacheReplay {
	t.Helper()
	f := &fakeLLM{
		toolCmd:   func(n int) string { return fillCmd(n, sizes[n-1]) },
		stopAfter: len(sizes),
		finals:    []string{budgetFinalJSON},
	}
	runBudgetEntrypoint(t, f, env...)
	var r cacheReplay
	prev := ""
	for _, req := range f.requests() {
		if req.tools == 0 {
			continue
		}
		var body struct {
			Tools    json.RawMessage   `json:"tools"`
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.Unmarshal(req.body, &body); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		b.Write(body.Tools)
		for _, m := range body.Messages {
			b.Write(m)
		}
		now, same := b.String(), 0
		for same < len(now) && same < len(prev) && now[same] == prev[same] {
			same++
		}
		r.sent += len(now)
		r.kept += same
		r.peak = max(r.peak, len(now))
		prev = now
	}
	return cacheReplay{r.sent / 3, r.kept / 3, r.peak / 3}
}

// replayMix is what a step reads: bytes per result, repeated.
var replayMix = map[string][]int{
	"small": {4000},
	"mixed": {6000, 25000, 3000, 14000, 800, 30000, 5000, 1500},
	"large": {25000},
}

func replaySizes(mix string, rounds int) []int {
	sizes := make([]int, rounds)
	for i := range sizes {
		sizes[i] = replayMix[mix][i%len(replayMix[mix])]
	}
	return sizes
}

func TestPromptCacheReuse_1235(t *testing.T) {
	t.Run("a medium step keeps most of its prefix", func(t *testing.T) {
		t.Parallel()
		r := replayCache(t, replaySizes("mixed", 30), "VORNIK_LLM_CONTEXT_SIZE=122880", "VORNIK_LLM_MAX_TOKENS=32768")
		if r.kept*100 < r.sent*80 { // 84% on 2026-12-25; 56% before #1313
			t.Errorf("%+v: under 80%% of the input could be read from a cache", r)
		}
	})
	// The size protection: no request may outgrow a small local model.
	for name, w := range map[string]struct {
		window, out int
	}{"16K window": {16384, 4096}, "32K window": {32768, 8192}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := replayCache(t, replaySizes("large", 20), "VORNIK_LLM_CONTEXT_SIZE="+itoa(w.window), "VORNIK_LLM_MAX_TOKENS="+itoa(w.out))
			if r.peak+w.out > w.window {
				t.Errorf("the largest request, %d tokens, and an answer of %d do not fit a window of %d", r.peak, w.out, w.window)
			}
		})
	}
}

// TestPromptCacheReuseTable_1235 prints the design's table:
//
//	CACHE_REPLAY=1 go test ./test/agent -run ReuseTable_1235 -v
//
// "cost" prices the input as Claude does: 1.25 for a write, 0.1 for a read.
func TestPromptCacheReuseTable_1235(t *testing.T) {
	if os.Getenv("CACHE_REPLAY") == "" {
		t.Skip("a measurement of about three minutes; set CACHE_REPLAY=1")
	}
	const page = 11900 // under the 12,000 characters above which old results are cut
	arms := map[string][]string{
		"before-1313":     {"VORNIK_TOOL_TRIM_START_BYTES=0"},
		"today":           nil,
		"near-the-window": {"VORNIK_TOOL_TRIM_START_BYTES=99999999"},
		"cut-first":       {"VORNIK_TOOL_RESULT_CONTEXT_BYTES=12000"},
		"cut-first-paged": {"VORNIK_TOOL_RESULT_CONTEXT_BYTES=12000", "VORNIK_MAX_TOOL_ITERATIONS=400"},
	}
	for _, rounds := range []int{8, 30, 90} {
		for mix := range replayMix {
			for _, w := range [][2]string{{"32768", "8192"}, {"122880", "32768"}, {"200000", "32768"}} {
				for arm, env := range arms {
					t.Run("", func(t *testing.T) {
						t.Parallel()
						sizes := replaySizes(mix, rounds)
						if arm == "cut-first-paged" { // the model reads every page
							var pages []int
							for _, n := range sizes {
								for ; n > page; n -= page {
									pages = append(pages, page)
								}
								pages = append(pages, n)
							}
							sizes = pages
						}
						r := replayCache(t, sizes, append([]string{"VORNIK_LLM_CONTEXT_SIZE=" + w[0], "VORNIK_LLM_MAX_TOKENS=" + w[1]}, env...)...)
						cost := (125*(r.sent-r.kept) + 10*r.kept) / 100
						t.Logf("window=%s rounds=%d mix=%s arm=%s %+v cost=%d", w[0], rounds, mix, arm, r, cost)
					})
				}
			}
		}
	}
}
