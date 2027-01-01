package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// The names that differ only in letters, or that an earlier version filed under
// another entry, are the model's to tell apart (GitHub #1466).
func TestResolverPrompt_1466_AnotherNumberIsAnotherThing(t *testing.T) {
	for _, want := range []string{"a different date, amount, version or other number", "even when", "aliases"} {
		if !strings.Contains(resolverSystemPrompt, want) {
			t.Errorf("the resolver prompt does not say %q", want)
		}
	}
}

// GitHub #1466: the counters of the later stages were written only at the end of
// a whole run, so a run that failed or found nothing to relate hid its share.
func TestRunChunk_1466_MetricsOnEveryWayOut(t *testing.T) {
	ok := func(s string) *fakeProvider { return says1459(reply{content: s}) }
	cutOff := func() *fakeProvider { return says1459(reply{finishReason: "length"}) }
	const badMatch = `[{"candidate_id":"cand-0","decision":"match","match_id":"kent-nowhere"}]`
	cases := []struct {
		name                      string
		extract, resolve, relate  *fakeProvider
		validate                  *fakeProvider
		wantErr                   bool
		resolver, relation, valid float64 // input tokens
		invalid                   float64
	}{
		{"the resolver is cut off", ok(twoEntities1459), cutOff(), ok(""), ok(""), true, 100, 0, 0, 0},
		{"one entity, its match names nothing", ok(oneEntity1459), ok(badMatch), ok(""), ok(""), false, 100, 0, 0, 1},
		{"the relationship stage is cut off", ok(twoEntities1459), ok(bothNew1459), cutOff(), ok(""), true, 100, 100, 0, 0},
		{"no relationship", ok(twoEntities1459), ok(bothNew1459), ok(`[]`), ok(""), false, 100, 100, 0, 0},
		{"the validator is cut off", ok(twoEntities1459), ok(bothNew1459), ok(oneEdge1459), cutOff(), true, 100, 100, 100, 0},
		{"a whole run, once", ok(twoEntities1459), ok(bothNew1459), ok(oneEdge1459), ok(valid1459), false, 100, 100, 100, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pipeline1459(t, &fakeUsageRecorder{}, c.extract, c.resolve, c.relate, c.validate)
			p.Metrics = NewMetrics(prometheus.NewRegistry())
			if _, err := p.RunChunk(context.Background(), chunk1459); (err != nil) != c.wantErr {
				t.Fatalf("RunChunk: err = %v, want an error: %v", err, c.wantErr)
			}
			for stage, want := range map[string]float64{"extractor": 100, "resolver": c.resolver, "relationship": c.relation, "validator": c.valid} {
				if got := testutil.ToFloat64(p.Metrics.StageTokensTotal.WithLabelValues(stage, "input")); got != want {
					t.Errorf("%s: %v input tokens counted, want %v", stage, got, want)
				}
			}
			if got := testutil.ToFloat64(p.Metrics.ResolverDecisionsTotal.WithLabelValues("invalid_match_id")); got != c.invalid {
				t.Errorf("invalid_match_id = %v, want %v", got, c.invalid)
			}
		})
	}
}
