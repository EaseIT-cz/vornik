package api

import (
	"context"
	"errors"
	"testing"
)

// GitHub #1023 item 2 (the 2026.12.2 audit, review e694 F2): a Responses
// stream cut after text closes its open message item, as incomplete, before
// response.failed, as the Anthropic stream closes its block before its error;
// Codex no longer sees an item left in progress.
func TestResponses1023_AFailedStreamClosesItsTextItem(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"par"}, err: errors.New("upstream exploded")}
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(stub)), responsesStreamBody)
	evs := sseNamedEvents(t, rr.Body.String())
	pos := map[string]int{}
	for i, e := range evs {
		if _, seen := pos[e.name]; !seen {
			pos[e.name] = i
		}
	}
	textDone, hasText := pos["response.output_text.done"]
	itemDone, hasItem := pos["response.output_item.done"]
	failed, hasFailed := pos["response.failed"]
	if !hasText || !hasItem || !hasFailed || textDone > failed || itemDone > failed {
		t.Fatalf("event order %v", pos)
	}
	item, _ := evs[itemDone].data["item"].(map[string]any)
	if item["status"] != "incomplete" {
		t.Fatalf("the cut item's status = %v, want incomplete", item["status"])
	}
}
