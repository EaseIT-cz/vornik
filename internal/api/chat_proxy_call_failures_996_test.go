package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #996 (agent-quality benchmark design §12.46.6-7): the chat proxy
// writes one llm_call_failures row per failed call of a checked execution,
// at each of its three answer sites, holding the code and never the
// provider's text.

type callFailureHarness996 struct {
	db    *sqlite.DB
	fails *sqlite.LLMCallFailureRepository
	exec  string
}

func newCallFailureHarness996(t *testing.T) callFailureHarness996 {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
	task := &persistence.Task{ID: "t996", ProjectID: "alpha", Priority: 50, Payload: []byte(`{}`), Status: persistence.TaskStatusQueued}
	require.NoError(t, tasks.Create(ctx, task))
	now := time.Now().UTC()
	require.NoError(t, execs.Create(ctx, &persistence.Execution{ID: "e996", TaskID: task.ID, ProjectID: "alpha",
		WorkflowID: "wf", WorkflowRevision: "r1", Status: persistence.ExecutionStatusRunning, CreatedAt: now, UpdatedAt: now}))
	return callFailureHarness996{db: db, fails: sqlite.NewLLMCallFailureRepository(db.DB), exec: "e996"}
}

// post sends one chat completion through a server wired with the harness's
// stores; execution "" sends no execution header.
func (h callFailureHarness996) post(t *testing.T, stub *streamingStub, body, execution string) int {
	t.Helper()
	s := NewServer(WithChatProvider(stub), WithLogger(zerolog.Nop()),
		WithExecutionRepository(sqlite.NewExecutionRepository(h.db.DB)), WithLLMCallFailureRepository(h.fails))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", bytes.NewReader([]byte(body)))
	if execution != "" {
		req.Header.Set("X-Vornik-Execution-ID", execution)
		req.Header.Set(headerStepID, "code")
	}
	rr := httptest.NewRecorder()
	s.ChatCompletions(rr, asModelCaller(req))
	return rr.Code
}

// waitCount polls the detached insert.
func (h callFailureHarness996) waitCount(t *testing.T, want int) map[string]int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, err := h.fails.CountByExecution(context.Background(), h.exec)
		require.NoError(t, err)
		n := 0
		for _, c := range got {
			n += c
		}
		if n >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const leak996 = "upstream said: api_key=sk-leak-996"

func TestChatProxyRecordsCallFailures996(t *testing.T) {
	h := newCallFailureHarness996(t)
	plain := `{"messages":[{"role":"user","content":"hi"}]}`
	stream := `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`

	// Site 1: the buffered error reply.
	require.Equal(t, http.StatusBadGateway, h.post(t, &streamingStub{model: "m", err: errors.New(leak996)}, plain, h.exec))
	// Site 2: the buffered nil response.
	require.Equal(t, http.StatusBadGateway, h.post(t, &streamingStub{model: "m"}, plain, h.exec))
	// Site 3: a stream that fails before any text.
	require.Equal(t, http.StatusBadGateway, h.post(t, &streamingStub{model: "m", err: errors.New(leak996)}, stream, h.exec))

	got := h.waitCount(t, 3)
	if got["PROVIDER_ERROR"] != 3 || len(got) != 1 {
		t.Fatalf("counts = %v, want PROVIDER_ERROR 3 (one per site)", got)
	}

	// The row holds the code and step, never the provider's text.
	rows, err := h.db.Query(`SELECT id, execution_id, step_id, error_code, recorded_at FROM llm_call_failures`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, exec, step, code, at string
		require.NoError(t, rows.Scan(&id, &exec, &step, &code, &at))
		if joined := strings.Join([]string{id, exec, step, code, at}, "|"); strings.Contains(joined, "sk-leak") {
			t.Fatalf("a failure row stored provider text: %s", joined)
		}
		if step != "code" {
			t.Errorf("step = %q, want the X-Vornik-Step-ID header's value", step)
		}
	}
	require.NoError(t, rows.Err())
}

func TestChatProxyRecordsNoFailureWhenNoneHappened996(t *testing.T) {
	h := newCallFailureHarness996(t)
	plain := `{"messages":[{"role":"user","content":"hi"}]}`
	ok := &streamingStub{model: "m", finalResp: buildOllamaOKResponse("m", "ok")}
	require.Equal(t, http.StatusOK, h.post(t, ok, plain, h.exec))
	// An external caller (no execution) that fails is not recorded either.
	require.Equal(t, http.StatusBadGateway, h.post(t, &streamingStub{model: "m", err: errors.New(leak996)}, plain, ""))
	time.Sleep(200 * time.Millisecond) // the detached insert, were there one
	if got := h.waitCount(t, 0); len(got) != 0 {
		t.Fatalf("counts = %v, want none: a success and an external call record nothing", got)
	}
}

// Review 65fa F2: a provider's 429 is recorded as UPSTREAM_RATE_LIMITED, the
// code the benchmark re-runs on, not as something it would only report.
func TestChatProxyRecordsARateLimitAsUpstream996(t *testing.T) {
	h := newCallFailureHarness996(t)
	rl := &chat.GatewayError{Status: 429, Message: "slow down " + leak996}
	require.Equal(t, http.StatusTooManyRequests,
		h.post(t, &streamingStub{model: "m", err: rl}, `{"messages":[{"role":"user","content":"hi"}]}`, h.exec))
	if got := h.waitCount(t, 1); got["UPSTREAM_RATE_LIMITED"] != 1 || len(got) != 1 {
		t.Fatalf("counts = %v, want UPSTREAM_RATE_LIMITED 1", got)
	}
}

// Review 65fa F1: an execution the proxy cannot find (or that is another
// project's) is refused before the provider is called, so nothing is
// recorded against it.
func TestChatProxyRecordsNothingForAnUnknownExecution996(t *testing.T) {
	h := newCallFailureHarness996(t)
	code := h.post(t, &streamingStub{model: "m", err: errors.New(leak996)}, `{"messages":[{"role":"user","content":"hi"}]}`, "e-not-mine")
	require.Equal(t, http.StatusForbidden, code)
	got, err := h.fails.CountByExecution(context.Background(), "e-not-mine")
	require.NoError(t, err)
	require.Empty(t, got)
}
