package registry

import (
	"strings"
	"testing"
)

// GitHub #1219 (agent runtime contract design §15): context_inputs names
// caller keys only; every key another writer owns is refused.
func TestWorkflowContextInputs_1219(t *testing.T) {
	ok := &Workflow{ContextInputs: []string{"topic", "constraints"}}
	if err := validateContextInputs(ok.ContextInputs); err != nil {
		t.Fatalf("refused: %v", err)
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = "k" + strings.Repeat("x", i)
	}
	for k := range contextInputOwnedKeys { // every owned key (code review 1189 F6)
		if err := validateContextInputs([]string{k}); err == nil {
			t.Errorf("owned key %q accepted", k)
		}
	}
	if len(contextInputOwnedKeys) != 14 {
		t.Errorf("design 09 §15 lists 14 owned keys; the map has %d", len(contextInputOwnedKeys))
	}
	for name, keys := range map[string][]string{
		"bad name":  {"1topic"},
		"duplicate": {"topic", "topic"},
		"17 keys":   many,
	} {
		if err := validateContextInputs(keys); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
