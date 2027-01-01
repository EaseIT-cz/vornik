package taintlineage

import "testing"

// GitHub #1292: the first approval of a task covers the texts it has read, a
// later one the addresses.
func TestApprovalKeys1292(t *testing.T) {
	roll := func(texts ...string) TaskTaint {
		r := Rollup([]StepTaint{Classify([]ToolCall{{Tool: "web_fetch", Input: "https://a.example"}})}, nil, true)
		r.TextHashes = texts
		return r
	}
	first := Decide(ModeEnforce, roll("h1", "h2"), nil)
	if !first.Park || first.Reapproval || first.SourceSetHash == roll().SourceSetHash {
		t.Fatalf("the first question: %+v", first)
	}
	approved := []string{first.SourceSetHash}
	if d := Decide(ModeEnforce, roll("h2", "h1", "h2"), approved); d.Park {
		t.Error("the same texts, in another order and twice, must pass")
	}
	for name, texts := range map[string][]string{"one more": {"h1", "h2", "h3"}, "one fewer": {"h1"}, "none": nil} {
		if d := Decide(ModeJudge, roll(texts...), approved); !d.Park || !d.Reapproval || d.SourceSetHash != roll().SourceSetHash {
			t.Errorf("%s: %+v", name, d)
		}
	}
	if d := Decide(ModeEnforce, roll("h9"), append(approved, roll().SourceSetHash)); d.Park {
		t.Error("an approval by address covers every text")
	}
	incomplete := roll("h1", "h2")
	incomplete.WalkComplete = false
	if d := Decide(ModeEnforce, incomplete, append(approved, roll().SourceSetHash)); !d.Park {
		t.Error("no approval covers an incomplete walk")
	}
	if d := Decide(ModeEnforce, TaskTaint{TextHashes: []string{"h1"}}, nil); d.SourceSetHash != "" {
		t.Error("without a source there is nothing to approve")
	}
}
