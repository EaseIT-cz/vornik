package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Author attribution (migration 282; memory design, amendment 2026-12-17,
// GitHub #1081): the companion read tools show who wrote a chunk by key id
// and current name, and filter by key id only. Regression level: the tool
// handler, where a client observes it. The Postgres behaviour (stamping,
// deleted and foreign keys, renames) is author_1081_integration_test.go.

func authorHit(id string, a Authorship) MemorySearchResult {
	return MemorySearchResult{ChunkID: id, ProjectID: "alpha", SourceName: id, Content: "c", Score: 0.5, ContentClass: "decision", Authorship: a}
}

func wrote(id, name string) Authorship     { return NewAuthorship(id, name, false) }
func requested(id, name string) Authorship { return NewAuthorship(id, name, true) }

func callRecallOn(t *testing.T, srv *Server, fake *fakeMemoryCompanion, args string) recallResult {
	t.Helper()
	srv.memoryCompanion = fake
	keyRepo := srv.apiKeyRepo.(*memAPIKeyRepo)
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolRecall(context.Background(), key, []byte(args))
	require.NoError(t, err)
	var out recallResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out
}

func callRecall(t *testing.T, fake *fakeMemoryCompanion, args string) recallResult {
	t.Helper()
	srv, _, _ := newCompanionMCPServer(t)
	return callRecallOn(t, srv, fake, args)
}

func TestCompanionRecall_HitsCarryAuthorAndRequestedBy_1081(t *testing.T) {
	out := callRecall(t, &fakeMemoryCompanion{recallReturn: []MemorySearchResult{
		authorHit("c1", wrote("akey_a", "alice")),
		authorHit("c2", requested("akey_b", "bob")),
		authorHit("c3", Authorship{}),
	}}, `{"query":"x"}`)
	require.Len(t, out.Hits, 3)
	assert.Equal(t, Authorship{Author: "alice", AuthorID: "akey_a"}, out.Hits[0].Authorship)
	assert.Equal(t, Authorship{RequestedBy: "bob", RequestedByID: "akey_b"}, out.Hits[1].Authorship,
		"an agent wrote a workflow's chunk: its task creator requested it")
	assert.Empty(t, out.Hits[2].Authorship, "an unattributed chunk reads as unknown")
}

// The filter matches the key id, never a name: two keys may share a name.
func TestCompanionRecall_FilterMatchesKeyIdNeverName_1081(t *testing.T) {
	fake := &fakeMemoryCompanion{recallReturn: []MemorySearchResult{
		authorHit("c1", wrote("akey_a", "alice")),
		authorHit("c2", wrote("akey_x", "alice")), // another key, same name
		authorHit("c3", requested("akey_a", "alice")),
		authorHit("c4", wrote("akey_a", "alice")),
	}}
	out := callRecall(t, fake, `{"query":"x","limit":2,"author_id":"akey_a"}`)
	require.Len(t, out.Hits, 2, "trimmed to the requested limit after the filter")
	assert.Equal(t, "c1", out.Hits[0].ChunkID)
	assert.Equal(t, "c3", out.Hits[1].ChunkID, "a chunk the key requested matches too")
	assert.Equal(t, 1, out.AuthorWithheld, "the other key's chunk was withheld, counted within the fetched hits")
	require.Len(t, fake.recallCalls, 1)
	assert.Equal(t, 50, fake.recallCalls[0].Opts.Limit, "the filter runs after the search, so the widest window is fetched")

	none := callRecall(t, &fakeMemoryCompanion{recallReturn: []MemorySearchResult{authorHit("c1", wrote("akey_a", "alice"))}}, `{"query":"x","author_id":"alice"}`)
	assert.Empty(t, none.Hits, "a name is not a key id: it matches nothing")
}

// The switch is read per request (WithAuthorAttribution): turning it off
// hides authorship at once, and an author_id filter is refused rather than
// ignored, so a scoped query cannot silently widen to every key's chunks.
func TestCompanionRecall_SwitchedOffHidesAuthorshipAndRefusesTheFilter_1081(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	on := true
	WithAuthorAttribution(func() bool { return on })(srv)
	fake := &fakeMemoryCompanion{recallReturn: []MemorySearchResult{
		authorHit("c1", wrote("akey_a", "alice")), authorHit("c2", wrote("akey_b", "bob")),
	}}
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)

	text, err := srv.companionToolRecall(context.Background(), key, []byte(`{"query":"x"}`))
	require.NoError(t, err)
	var out recallResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.Len(t, out.Hits, 2)
	assert.Equal(t, "alice", out.Hits[0].Author, "on: authorship shown")

	on = false // no restart: the next request reads the switch
	text, err = srv.companionToolRecall(context.Background(), key, []byte(`{"query":"x"}`))
	require.NoError(t, err)
	out = recallResult{}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	for _, h := range out.Hits {
		assert.Empty(t, h.Authorship, "off: no hit carries an author")
	}
	assert.NotContains(t, text, "author_withheld")

	_, err = srv.companionToolRecall(context.Background(), key, []byte(`{"query":"x","author_id":"akey_a"}`))
	require.ErrorIs(t, err, errAuthorFilterOff, "off: an author_id filter is refused, never ignored")
	_, err = srv.companionToolRecentMemory(context.Background(), key, []byte(`{"author_id":"akey_a"}`))
	require.ErrorIs(t, err, errAuthorFilterOff)
}

// A caller-supplied tag must not change the author: remember() refuses an
// author argument, and author_id is no remember argument either.
func TestCompanionRemember_RefusesACallerSuppliedAuthor(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fake := &fakeMemoryCompanion{}
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, true)
	for _, arg := range []string{`"author":"someone-else"`, `"author_id":"akey_someone"`} {
		_, err := srv.companionToolRemember(context.Background(), key, []byte(`{"content":"hello hello hello hello hello hello",`+arg+`}`))
		require.Error(t, err, arg)
		assert.Contains(t, err.Error(), "author", "refused as an unknown argument, not for another reason")
	}
	assert.Empty(t, fake.rememberCalls, "nothing is deposited under a spoofed author")
}

func TestCompanionRecentMemory_AuthorIdFilterAndFields_1081(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fake := &fakeMemoryCompanion{recentMemoryReturn: []RecentMemoryEntry{{ChunkID: "c1", Content: "x", Authorship: wrote("akey_a", "alice")}}}
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolRecentMemory(context.Background(), key, []byte(`{"author_id":" akey_a "}`))
	require.NoError(t, err)
	require.Len(t, fake.recentMemoryCalls, 1)
	assert.Equal(t, "akey_a", fake.recentMemoryCalls[0].Author, "the trimmed key id reaches the store")
	var out recentMemoryResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.Len(t, out.Entries, 1)
	assert.Equal(t, Authorship{Author: "alice", AuthorID: "akey_a"}, out.Entries[0].Authorship)
}

type authorCountingFake struct {
	*fakeMemoryCompanion
	rows []AuthorCount
}

func (f authorCountingFake) ListAuthors(context.Context, string) ([]AuthorCount, error) {
	return f.rows, nil
}

func TestCompanionListScopes_AuthorBreakdownByKey_1081(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.memoryCompanion = authorCountingFake{&fakeMemoryCompanion{}, []AuthorCount{{"akey_b", "bob", 40}, {"akey_gone", "", 3}, {"", "", 7}}}
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolListScopes(context.Background(), key)
	require.NoError(t, err)
	var out listScopesResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, []listScopesAuthor{{"akey_b", "bob", 40}, {"akey_gone", "", 3}, {"", "", 7}}, out.Authors)

	WithAuthorAttribution(func() bool { return false })(srv)
	text, err = srv.companionToolListScopes(context.Background(), key)
	require.NoError(t, err)
	out = listScopesResult{}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Empty(t, out.Authors, "with attribution off list_scopes names no author")
}

// GitHub #1175 C2-F1 (found at review, the 2026.12.5 audit): memory_list with
// a query filters by author after the search, as recall does, but did not say
// so: a short page read as everything the memory holds.
func TestCompanionMemoryList_QuerySaysWhatTheAuthorFilterWithheld_1175(t *testing.T) {
	srv, fake, raw := memoryListServer(t)
	fake.recallReturn = []MemorySearchResult{
		authorHit("c1", wrote("akey_a", "alice")),
		authorHit("c2", wrote("akey_b", "bob")),
		authorHit("c3", wrote("akey_a", "alice")),
		authorHit("c4", requested("akey_b", "bob")), // after the page is full
	}
	list := func(args map[string]any) memoryListResult {
		text, isErr := callTool(t, srv, raw, "memory_list", args)
		require.False(t, isErr, text)
		var out memoryListResult
		require.NoError(t, json.Unmarshal([]byte(text), &out))
		return out
	}
	out := list(map[string]any{"query": "x", "limit": 1, "author_id": "akey_a"})
	require.Len(t, out.Items, 1)
	assert.Equal(t, 4, out.Examined)
	assert.Equal(t, 2, out.AuthorWithheld, "every fetched hit of another key counts, also past a full page")

	assert.Zero(t, list(map[string]any{"query": "x"}).AuthorWithheld, "without the filter nothing is withheld")
}
