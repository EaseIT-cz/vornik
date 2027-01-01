package api

// GitHub #1112 (LLD 26 §6): a key may carry a tool allowlist. The gate
// applies it last, so tools/list offers the intersection of the list and
// what the key may call, a call outside it is refused with TOOL_NOT_ALLOWED,
// and every earlier refusal keeps its own text.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
)

func offeredNames1112(t *testing.T, f *diagFixture, raw string) []string {
	t.Helper()
	key, err := f.keyRepo.LookupActiveByHash(context.Background(), apikey.Hash(raw))
	require.NoError(t, err)
	var names []string
	for _, d := range f.srv.companionToolsFor(key) {
		names = append(names, d.Name)
	}
	sort.Strings(names)
	return names
}

func TestCompanionToolsAllowlist1112_OffersExactlyTheListedTools(t *testing.T) {
	f := newDiagFixture(t)
	raw, _ := seedCompanionKey(t, f.keyRepo, "alpha", nil)
	row := f.keyRepo.rows[len(f.keyRepo.rows)-1]
	row.MemoryRead, row.MemoryWrite = true, true
	row.AllowedTools = []string{"recall", "remember"}

	assert.Equal(t, []string{"recall", "remember"}, offeredNames1112(t, f, raw))
	for _, tool := range []string{"memory_list", "recent_memory", "whoami", "report_problem", "delegate", "list"} {
		_, text, isErr := f.call(t, raw, tool, map[string]any{})
		require.True(t, isErr, "%s must be refused", tool)
		assert.Contains(t, text, "TOOL_NOT_ALLOWED: "+tool+" is not in this key's tool list", tool)
		assert.NotContains(t, text, "remember", "the refusal does not echo the list")
	}
	for _, tool := range []string{"recall", "remember"} {
		_, text, _ := f.call(t, raw, tool, map[string]any{})
		assert.NotContains(t, text, "TOOL_NOT_ALLOWED", "%s is listed and in scope", tool)
		assert.NotContains(t, text, "this key lacks", tool)
	}
}

// Every earlier refusal still wins: a listed tool the key's scopes forbid is
// refused with the scope's text and never offered.
func TestCompanionToolsAllowlist1112_ScopeRefusalComesFirst(t *testing.T) {
	f := newDiagFixture(t)
	raw, _ := seedCompanionKey(t, f.keyRepo, "alpha", nil)
	row := f.keyRepo.rows[len(f.keyRepo.rows)-1]
	row.MemoryRead, row.MemoryWrite = true, false
	row.AllowedTools = []string{"recall", "remember"}

	assert.Equal(t, []string{"recall"}, offeredNames1112(t, f, raw))
	_, text, isErr := f.call(t, raw, "remember", map[string]any{})
	require.True(t, isErr)
	assert.Contains(t, text, "this key lacks memory_write")
}

// Offered equals callable across scope combinations for an allowlisted key,
// as TestCompanionToolsScope844_OfferedExactlyWhenCallable pins without one.
func TestCompanionToolsAllowlist1112_OfferedExactlyWhenCallable(t *testing.T) {
	f := newDiagFixture(t)
	raw, _ := seedCompanionKey(t, f.keyRepo, "alpha", nil)
	row := f.keyRepo.rows[len(f.keyRepo.rows)-1]
	row.AllowedTools = []string{"recall", "remember", "skill_search", "whoami"}
	for mask := 0; mask < 8; mask++ {
		row.MemoryRead, row.MemoryWrite, row.SkillRead = mask&1 != 0, mask&2 != 0, mask&4 != 0
		offered := map[string]bool{}
		for _, n := range offeredNames1112(t, f, raw) {
			offered[n] = true
		}
		for _, d := range companionToolDefs() {
			_, text, isErr := f.call(t, raw, d.Name, map[string]any{})
			gated := isErr && (strings.Contains(text, "TOOL_NOT_ALLOWED") || strings.Contains(text, "this key lacks") ||
				strings.Contains(text, "DELEGATE_DISABLED") || strings.Contains(text, "AGENT_ADMIN") || strings.Contains(text, "BROKER_PROJECT") ||
				strings.Contains(text, "SCHEDULE_KEY_KIND"))
			if offered[d.Name] == gated {
				t.Errorf("scopes %03b: %s offered=%v but gate-refused=%v (%s)", mask, d.Name, offered[d.Name], gated, text)
			}
		}
	}
}

// A nil key is not a path tools/list serves; if one ever reaches
// companionToolsFor it is offered nothing, never everything.
func TestCompanionToolsAllowlist1112_NilKeyIsOfferedNothing(t *testing.T) {
	f := newDiagFixture(t)
	assert.Empty(t, f.srv.companionToolsFor(nil))
}
