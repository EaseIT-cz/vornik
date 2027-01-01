package dispatcher

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/memory"
)

// memCorrector is the in-memory MemoryCorrector stub. It records
// every call so the test can assert on the args the dispatcher
// passed through.
type memCorrector struct {
	refuted         []memory.RefutedChunk
	refuteErr       error
	lastRefuteClaim string
	lastRefuteMax   int
	lastRefuteProj  string

	// memory_forget stub state.
	forgetResult   *memory.RefutedChunk
	forgetErr      error
	lastForgetProj string
	lastForgetID   string
}

func (m *memCorrector) RefuteByClaim(_ context.Context, projectID, claim string, max int) ([]memory.RefutedChunk, error) {
	m.lastRefuteProj = projectID
	m.lastRefuteClaim = claim
	m.lastRefuteMax = max
	if m.refuteErr != nil {
		return nil, m.refuteErr
	}
	return m.refuted, nil
}
func (m *memCorrector) ForgetByID(_ context.Context, projectID, chunkID string) (*memory.RefutedChunk, error) {
	m.lastForgetProj = projectID
	m.lastForgetID = chunkID
	if m.forgetErr != nil {
		return nil, m.forgetErr
	}
	return m.forgetResult, nil
}

// newTestExecutor returns a ToolExecutor for a conversation that may write
// memory (sharedCtx), with a writer that keeps every correction.
func newTestExecutor(c MemoryCorrector) *ToolExecutor {
	return &ToolExecutor{
		memoryCorrector: c,
		memoryWrite:     &stubMemoryWriteGate{allow: map[string]bool{testMemChannel + "|" + testMemSession: true}},
		chatMemory: &fakeChatMemoryWriter{result: memory.ChatMemoryIngestResult{
			ArtifactID: "chatcorrection_1", ChunkIDs: []string{"chunk_corr_1"}, Stats: memory.IngestStats{Admitted: 1},
		}},
		logger: zerolog.Nop(),
	}
}

// TestMemoryCorrect_HappyPath — three matching chunks land
// refuted; the correction lands as a new chunk. The
// tool output must mention both side effects so the LLM relays
// them to the operator.
func TestMemoryCorrect_HappyPath(t *testing.T) {
	c := &memCorrector{
		refuted: []memory.RefutedChunk{
			{ID: "chunk_a", SourceName: "cv-2024.md", Preview: "Alice, born 1985 …", Score: 0.72},
			{ID: "chunk_b", SourceName: "cv-2023.md", Preview: "Alice 1985 …", Score: 0.61},
		},
	}
	te := newTestExecutor(c)
	args := `{"wrong_claim":"Alice was born in 1985","correction":"Alice was born in 1990.","project_id":"family","max_refutes":5}`

	res := te.memoryCorrect(sharedCtx(), args, "family", []string{"*"})
	body := res.Content
	for _, want := range []string{
		"Refuted 2 memory chunk",
		"chunk_a",
		"chunk_b",
		"chunk_corr_1",
		"Stored correction",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("tool output missing %q. body=%s", want, body)
		}
	}
	// Args passed through cleanly to the corrector.
	if c.lastRefuteClaim != "Alice was born in 1985" {
		t.Errorf("wrong_claim passthrough: %q", c.lastRefuteClaim)
	}
	if got := te.chatMemory.(*fakeChatMemoryWriter).corrections; len(got) != 1 || got[0] != "family|Alice was born in 1990." {
		t.Errorf("correction passthrough: %q", got)
	}
	if c.lastRefuteProj != "family" {
		t.Errorf("project passthrough wrong: refute=%q", c.lastRefuteProj)
	}
	if strings.Contains(body, "verified,") && !strings.Contains(body, "not verified") {
		t.Errorf("the reply calls a model's words verified: %s", body)
	}
	if c.lastRefuteMax != 5 {
		t.Errorf("max_refutes passthrough: %d", c.lastRefuteMax)
	}
}

// TestMemoryCorrect_NoMatchesStillInsertsCorrection — when the
// hybrid search returns no hits, we still want to record the
// correction (operator may be teaching the system a new fact).
// The tool output mentions the no-op refute path so the LLM can
// report the asymmetry to the operator.
func TestMemoryCorrect_NoMatchesStillInsertsCorrection(t *testing.T) {
	c := &memCorrector{refuted: nil}
	te := newTestExecutor(c)
	args := `{"wrong_claim":"unknown fact","correction":"Alice's real birthday is 1990-05-12.","project_id":"family"}`

	res := te.memoryCorrect(sharedCtx(), args, "family", []string{"*"})
	body := res.Content
	if !strings.Contains(body, "nothing was down-weighted") {
		t.Errorf("missing no-match notice: %s", body)
	}
	if !strings.Contains(body, "chunk_corr_1") {
		t.Errorf("correction should still land: %s", body)
	}
}

// TestMemoryCorrect_RejectsMissingArgs — wrong_claim and
// correction are required. Operator-facing validation lives in
// the tool handler so the LLM gets a clear error string back.
func TestMemoryCorrect_RejectsMissingArgs(t *testing.T) {
	te := newTestExecutor(&memCorrector{})
	cases := []struct {
		args    string
		wantMsg string
	}{
		{`{}`, "wrong_claim is required"},
		{`{"wrong_claim":"  "}`, "wrong_claim is required"},
		{`{"wrong_claim":"x"}`, "correction is required"},
		{`{"wrong_claim":"x","correction":"  "}`, "correction is required"},
	}
	for _, tc := range cases {
		t.Run(tc.args, func(t *testing.T) {
			res := te.memoryCorrect(sharedCtx(), tc.args, "family", []string{"*"})
			if !strings.Contains(res.Content, tc.wantMsg) {
				t.Errorf("body = %q, want substring %q", res.Content, tc.wantMsg)
			}
		})
	}
}

// The correction is stored first: when the refute then fails, the tool says
// that both facts can still surface.
func TestMemoryCorrect_RefuteFailureReports(t *testing.T) {
	c := &memCorrector{refuteErr: errors.New("DB connection lost")}
	te := newTestExecutor(c)
	res := te.memoryCorrect(sharedCtx(), `{"wrong_claim":"x","correction":"y","project_id":"family"}`, "family", []string{"*"})
	for _, want := range []string{"chunk_corr_1", "could not be marked", "DB connection lost"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("missing %q in body: %s", want, res.Content)
		}
	}
}

// GitHub #1703 (security audit #1697): a chat turn could write a "verified
// operator correction" and retire facts from any conversation, also one the
// operator never let write memory. Both tools now ask the grant remember asks.
func TestMemoryCorrectAndForget_NeedTheMemoryWriteGrant_1703(t *testing.T) {
	ungranted := WithOperatorID(WithCallSiteForTest(context.Background(), "telegram", "42"), testMemOperator)
	noChannel := WithOperatorID(context.Background(), testMemOperator)
	for name, ctx := range map[string]context.Context{"channel without the grant": ungranted, "no channel": noChannel} {
		t.Run(name, func(t *testing.T) {
			c := &memCorrector{forgetResult: &memory.RefutedChunk{ID: "chunk_a"}}
			te := newTestExecutor(c)
			res := te.memoryCorrect(ctx, `{"wrong_claim":"x","correction":"y"}`, "family", []string{"*"})
			if res.Content != rememberUnavailable {
				t.Errorf("memory_correct = %q, want the refusal of remember", res.Content)
			}
			res = te.memoryForget(ctx, `{"chunk_id":"chunk_a"}`, "family", []string{"*"})
			if res.Content != forgetUnavailable {
				t.Errorf("memory_forget = %q, want a refusal", res.Content)
			}
			if c.lastRefuteClaim != "" || c.lastForgetID != "" || len(te.chatMemory.(*fakeChatMemoryWriter).corrections) != 0 {
				t.Error("memory was changed from a conversation without the grant")
			}
		})
	}
}

// GitHub #1703: a correction the gates did not keep (a duplicate, a secret
// dump) leaves the old fact alone, and one that nobody can be named for is not
// taken at all.
func TestMemoryCorrect_NothingChangesWhenTheCorrectionIsNotKept_1703(t *testing.T) {
	c := &memCorrector{refuted: []memory.RefutedChunk{{ID: "chunk_a"}}}
	te := newTestExecutor(c)
	te.chatMemory = &fakeChatMemoryWriter{} // admits nothing
	args := `{"wrong_claim":"x","correction":"y"}`
	if res := te.memoryCorrect(sharedCtx(), args, "family", []string{"*"}); !strings.Contains(res.Content, "Nothing was kept") {
		t.Errorf("body = %q", res.Content)
	}
	nobody := WithCallSiteForTest(context.Background(), testMemChannel, testMemSession)
	if res := newTestExecutor(c).memoryCorrect(nobody, args, "family", []string{"*"}); !strings.Contains(res.Content, "Nothing was changed") {
		t.Errorf("body without a speaker = %q", res.Content)
	}
	if c.lastRefuteClaim != "" {
		t.Error("the old fact was refuted although the correction was not stored")
	}
}

// TestMemoryCorrect_DisabledMessage — when no corrector is
// wired (single-tenant deployments without memory), the tool
// returns a clean "not enabled" message rather than 500-ing.
func TestMemoryCorrect_DisabledMessage(t *testing.T) {
	te := newTestExecutor(nil)
	res := te.memoryCorrect(sharedCtx(),
		`{"wrong_claim":"x","correction":"y"}`, "family", nil)
	if !strings.Contains(res.Content, "Memory correction is not enabled") {
		t.Errorf("body = %q, want disabled notice", res.Content)
	}
}

// TestMemoryCorrect_ScopedProjectRejected — caller specifies
// project_id that's outside the session's allowed set. The
// dispatcher's existing scoping helper (`resolveProjectAllowed`)
// must short-circuit before any DB mutation; we assert via the
// "Access to project" message it returns.
func TestMemoryCorrect_ScopedProjectRejected(t *testing.T) {
	c := &memCorrector{}
	te := newTestExecutor(c)
	args := `{"wrong_claim":"x","correction":"y","project_id":"family"}`
	res := te.memoryCorrect(sharedCtx(), args, "snake", []string{"snake"})
	if !strings.Contains(res.Content, "not permitted") &&
		!strings.Contains(res.Content, "not allowed") {
		t.Errorf("expected scope rejection; body=%s", res.Content)
	}
	if c.lastRefuteClaim != "" {
		t.Error("corrector called despite scope rejection — IDOR leak")
	}
}

// TestMemoryCorrectDescriptor — pin the LLM-visible shape so a
// silent rename / param drop trips this test rather than
// silently breaking the conversational contract the LLM was
// trained against in production.
func TestMemoryCorrectDescriptor(t *testing.T) {
	d := memoryCorrectDescriptor()
	if d.Function.Name != "memory_correct" {
		t.Errorf("tool name = %q, want memory_correct", d.Function.Name)
	}
	for _, want := range []string{"wrong_claim", "correction"} {
		if !strings.Contains(string(d.Function.Parameters), want) {
			t.Errorf("schema missing required field %q", want)
		}
	}
	// Compile-time guard: the descriptor satisfies the chat.Tool shape.
	requireToolDescriptor(d)
}

func requireToolDescriptor(chat.Tool) {}
