package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Author attribution (migration 271): the companion read tools show who
// wrote a chunk and filter by it. Regression level: the tool handler, where a
// client observes it.

func authorHit(id, author string) MemorySearchResult {
	return MemorySearchResult{ChunkID: id, ProjectID: "alpha", SourceName: id, Content: "c", Score: 0.5, ContentClass: "decision", Author: author}
}

func callRecall(t *testing.T, fake *fakeMemoryCompanion, args string) recallResult {
	t.Helper()
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolRecall(context.Background(), key, []byte(args))
	require.NoError(t, err)
	var out recallResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out
}

func TestCompanionRecall_HitsCarryAuthor(t *testing.T) {
	out := callRecall(t, &fakeMemoryCompanion{recallReturn: []MemorySearchResult{authorHit("c1", "alice"), authorHit("c2", "")}}, `{"query":"x"}`)
	require.Len(t, out.Hits, 2)
	assert.Equal(t, "alice", out.Hits[0].Author)
	assert.Empty(t, out.Hits[1].Author, "an unattributed chunk reads as unknown")
}

func TestCompanionRecall_AuthorFilterKeepsOnlyThatAuthor(t *testing.T) {
	fake := &fakeMemoryCompanion{recallReturn: []MemorySearchResult{authorHit("c1", "alice"), authorHit("c2", "bob"), authorHit("c3", "bob")}}
	out := callRecall(t, fake, `{"query":"x","limit":1,"author":"bob"}`)
	require.Len(t, out.Hits, 1, "trimmed to the requested limit after the filter")
	assert.Equal(t, "c2", out.Hits[0].ChunkID)
	require.Len(t, fake.recallCalls, 1)
	assert.Equal(t, 50, fake.recallCalls[0].Opts.Limit, "the filter runs after the search, so the widest window is fetched")
}

// A caller-supplied tag must not change the author: remember() takes no
// author argument and the tool refuses unknown arguments.
func TestCompanionRemember_RefusesACallerSuppliedAuthor(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fake := &fakeMemoryCompanion{}
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, true)
	_, err := srv.companionToolRemember(context.Background(), key, []byte(`{"content":"hello hello hello hello hello hello","author":"someone-else"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "author", "refused as an unknown argument, not for another reason")
	assert.Empty(t, fake.rememberCalls, "nothing is deposited under a spoofed author")
}

func TestCompanionRecentMemory_AuthorFilterAndField(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fake := &fakeMemoryCompanion{recentMemoryReturn: []RecentMemoryEntry{{ChunkID: "c1", Content: "x", Author: "ddubravec"}}}
	srv.memoryCompanion = fake
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolRecentMemory(context.Background(), key, []byte(`{"author":" ddubravec "}`))
	require.NoError(t, err)
	require.Len(t, fake.recentMemoryCalls, 1)
	assert.Equal(t, "ddubravec", fake.recentMemoryCalls[0].Author)
	var out recentMemoryResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.Len(t, out.Entries, 1)
	assert.Equal(t, "ddubravec", out.Entries[0].Author)
}

type authorCountingFake struct {
	*fakeMemoryCompanion
	rows []AuthorCount
}

func (f authorCountingFake) ListAuthors(context.Context, string) ([]AuthorCount, error) {
	return f.rows, nil
}

func TestCompanionListScopes_AuthorBreakdown(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.memoryCompanion = authorCountingFake{&fakeMemoryCompanion{}, []AuthorCount{{"bob", 40}, {"", 7}}}
	_, key := seedCompanionKeyWithCaps(t, keyRepo, "alpha", nil, true, false)
	text, err := srv.companionToolListScopes(context.Background(), key)
	require.NoError(t, err)
	var out listScopesResult
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, []listScopesAuthor{{"bob", 40}, {"", 7}}, out.Authors)
}
