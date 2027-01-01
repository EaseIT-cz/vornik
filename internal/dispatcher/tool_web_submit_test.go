// Tests for the web_submit dispatcher tool — the daemon-side security core of
// the supervised web-write feature. They mirror tool_send_email_test.go's
// boundary-gate shape: a fake ScraperWriteClient + an in-memory WebWriteRepo
// stand in for the real seams, and every gate is asserted to refuse with
// human-readable ToolResult.Content (never a Go error) before any side effect.
//
// TDD discipline (feedback_tdd_coverage): tests first, every gate exercised.
package dispatcher

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// ---------- fakes ----------

// fakeScraperWriteClient records Preview/Submit calls and returns canned
// results so a test can pin the routing + assert nothing fired past a gate.
type fakeScraperWriteClient struct {
	mu sync.Mutex

	previewCalls []PreviewReq
	submitCalls  []SubmitReq

	previewResult PreviewResult
	previewErr    error
	submitResult  SubmitResult
	submitErr     error
}

func (f *fakeScraperWriteClient) Preview(_ context.Context, req PreviewReq) (PreviewResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previewCalls = append(f.previewCalls, req)
	return f.previewResult, f.previewErr
}

func (f *fakeScraperWriteClient) Submit(_ context.Context, req SubmitReq) (SubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitCalls = append(f.submitCalls, req)
	return f.submitResult, f.submitErr
}

func (f *fakeScraperWriteClient) previewCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.previewCalls)
}

func (f *fakeScraperWriteClient) submitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.submitCalls)
}

// fakeWebWriteRepo is an in-memory persistence.WebWriteRepo for unit tests. It
// records CAS invocations so a test can assert the irreversible submit only
// fires after the single-winner CAS.
type fakeWebWriteRepo struct {
	mu       sync.Mutex
	rows     map[string]*persistence.WebWriteAction
	casCalls int
	seq      int
	// casAlwaysLoses simulates a concurrent winner: Get still reports the row
	// approved, but CASToSubmitting returns (false, nil) as if another caller
	// already transitioned it — the single-winner double-submit guard's loser.
	casAlwaysLoses bool
}

func newFakeWebWriteRepo() *fakeWebWriteRepo {
	return &fakeWebWriteRepo{rows: map[string]*persistence.WebWriteAction{}}
}

func (r *fakeWebWriteRepo) put(a *persistence.WebWriteAction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows[a.SubmissionID] = a
}

func (r *fakeWebWriteRepo) Create(_ context.Context, a *persistence.WebWriteAction) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.SubmissionID == "" {
		r.seq++
		a.SubmissionID = "webwrite_test_" + string(rune('a'+r.seq))
	}
	if a.Status == "" {
		a.Status = "pending"
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	cp := *a
	r.rows[a.SubmissionID] = &cp
	return nil
}

func (r *fakeWebWriteRepo) Get(_ context.Context, submissionID string) (*persistence.WebWriteAction, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.rows[submissionID]
	if !ok {
		return nil, sql.ErrNoRows
	}
	cp := *a
	return &cp, nil
}

func (r *fakeWebWriteRepo) Approve(_ context.Context, submissionID, tokenHash, approver string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.rows[submissionID]
	if !ok || a.Status != "pending" {
		return persistence.ErrNoTransition
	}
	a.Status = "approved"
	a.ApprovalTokenHash = tokenHash
	a.Approver = approver
	a.DecidedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
	return nil
}

func (r *fakeWebWriteRepo) CASToSubmitting(_ context.Context, submissionID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.casCalls++
	if r.casAlwaysLoses {
		return false, nil
	}
	a, ok := r.rows[submissionID]
	if !ok || a.Status != "approved" {
		return false, nil
	}
	a.Status = "submitting"
	a.TokenConsumedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
	return true, nil
}

func (r *fakeWebWriteRepo) Finalize(_ context.Context, submissionID, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.rows[submissionID]
	if !ok || a.Status != "submitting" {
		return persistence.ErrNoTransition
	}
	a.Status = status
	a.SubmittedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
	return nil
}

func (r *fakeWebWriteRepo) Resolve(_ context.Context, submissionID, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.rows[submissionID]
	if !ok || (a.Status != "unknown" && a.Status != "submitting") {
		return persistence.ErrNoTransition
	}
	a.Status = status
	return nil
}

func (r *fakeWebWriteRepo) Reject(_ context.Context, submissionID, approver string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.rows[submissionID]
	if !ok || (a.Status != "pending" && a.Status != "approved") {
		return persistence.ErrNoTransition
	}
	a.Status = "rejected"
	a.Approver = approver
	return nil
}

func (r *fakeWebWriteRepo) createdRows() []*persistence.WebWriteAction {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*persistence.WebWriteAction, 0, len(r.rows))
	for _, a := range r.rows {
		out = append(out, a)
	}
	return out
}

func (r *fakeWebWriteRepo) casCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.casCalls
}

// ---------- test-local option helpers ----------

func withScraperWriteClient(c ScraperWriteClient) func(*ToolExecutor) {
	return func(te *ToolExecutor) { te.scraperWriteClient = c }
}
func withWebWriteRepo(repo persistence.WebWriteRepo) func(*ToolExecutor) {
	return func(te *ToolExecutor) { te.webWriteRepo = repo }
}
func withWebWrites(c config.WebDaemonConfig) func(*ToolExecutor) {
	return func(te *ToolExecutor) { te.webWrites = c }
}
func withWebWriteTokenStore(s *WebWriteTokenStore) func(*ToolExecutor) {
	return func(te *ToolExecutor) { te.webWriteTokenStore = s }
}

// loadWebRegistry stages a single project "p1" whose web.write_allowlist holds
// the supplied entries, then loads it into a real registry so the tool's
// GetProject(...).Web.WriteAllowlist lookup exercises the production path.
func loadWebRegistry(t *testing.T, allowlist ...string) *registry.Registry {
	t.Helper()
	configDir := t.TempDir()
	for _, d := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(configDir, d), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "swarms", "s1.md"), []byte(`---
swarmId: "s1"
roles:
  - name: "coder"
    runtime:
      image: "test:latest"
---
`), 0o644); err != nil {
		t.Fatalf("write swarm: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "workflows", "wf.md"), []byte(`---
workflowId: "wf"
entrypoint: "run"
steps:
  run:
    type: "agent"
    prompt: "do work"
    role: "coder"
    on_success: "done"
terminals:
  done:
    status: "COMPLETED"
---
`), 0o644); err != nil {
		t.Fatalf("write workflow: %v", err)
	}
	var allowYAML strings.Builder
	for _, h := range allowlist {
		allowYAML.WriteString("    - \"" + h + "\"\n")
	}
	projYAML := `projectId: "p1"
displayName: "Test Project"
swarmId: "s1"
defaultWorkflowId: "wf"
web:
  write_allowlist:
` + allowYAML.String()
	if err := os.WriteFile(filepath.Join(configDir, "projects", "p1.yaml"), []byte(projYAML), 0o644); err != nil {
		t.Fatalf("write project: %v", err)
	}
	reg := registry.New()
	if err := reg.Load(configDir); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	return reg
}

// previewArgs builds a mode=preview arg payload.
func previewArgs(t *testing.T, url string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"mode":   "preview",
		"url":    url,
		"fields": []map[string]string{{"selector": "#name", "value": "Ada"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---------- tests ----------

// TestWebSubmit_NilWiring — without BOTH the scraper client and the store the
// tool is a nil-wiring HARD gate that refuses gracefully.
func TestWebSubmit_NilWiring(t *testing.T) {
	// Only the repo wired (scraper nil): still HARD-refuse.
	te := newExecutor(withWebWriteRepo(newFakeWebWriteRepo()), withWebWrites(config.WebDaemonConfig{Writes: "on"}))
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "not configured") {
		t.Errorf("expected 'not configured' HARD gate, got %q", res.Content)
	}
	// Neither wired.
	te2 := newExecutor(withWebWrites(config.WebDaemonConfig{Writes: "on"}))
	res2 := te2.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res2.Content), "not configured") {
		t.Errorf("expected 'not configured' HARD gate, got %q", res2.Content)
	}
}

// TestWebSubmit_WritesOff_RefusedRegardlessOfAllowlist — with the daemon toggle
// off, the tool refuses BEFORE parsing args or touching the scraper, even when
// the host is on the project allowlist.
func TestWebSubmit_WritesOff_RefusedRegardlessOfAllowlist(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	// webWrites zero value ⇒ "off".
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "disabled") {
		t.Errorf("expected 'disabled' refusal, got %q", res.Content)
	}
	if scraper.previewCount() != 0 {
		t.Error("scraper must not be called when web.writes=off")
	}
}

// TestWebSubmit_NoActiveProject — routes by active project; unset is a clear error.
func TestWebSubmit_NoActiveProject(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "", []string{"*"})
	if !strings.Contains(strings.ToLower(res.Content), "project") {
		t.Errorf("expected active-project error, got %q", res.Content)
	}
	if scraper.previewCount() != 0 {
		t.Error("scraper must not be called without an active project")
	}
}

// TestWebSubmit_ProjectNotAllowed — session-scope guard.
func TestWebSubmit_ProjectNotAllowed(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p2", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "not permitted") {
		t.Errorf("expected scope denial, got %q", res.Content)
	}
	if scraper.previewCount() != 0 {
		t.Error("scraper must not be called for an out-of-scope project")
	}
}

// TestWebSubmit_WritesOn_HostNotEligible — mode=on + host not on the project
// WriteAllowlist → "not write-eligible", no scraper call.
func TestWebSubmit_WritesOn_HostNotEligible(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://evil.test/x"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "not write-eligible") {
		t.Errorf("expected 'not write-eligible', got %q", res.Content)
	}
	if scraper.previewCount() != 0 {
		t.Error("scraper must not be called for a non-eligible host")
	}
}

// TestWebSubmit_WritesOn_EmptyAllowlist_Refused — deny-by-default: an empty
// allowlist refuses every host.
func TestWebSubmit_WritesOn_EmptyAllowlist_Refused(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t)), // empty write_allowlist
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "not write-eligible") {
		t.Errorf("expected deny-by-default refusal, got %q", res.Content)
	}
	if scraper.previewCount() != 0 {
		t.Error("scraper must not be called under an empty allowlist")
	}
}

// TestWebSubmit_Insecure_HostNotInAllowlist_Allowed — mode=insecure bypasses the
// allowlist: the preview proceeds even for a host not listed, and the persisted
// row is tagged insecure_bypass=true.
func TestWebSubmit_Insecure_HostNotInAllowlist_Allowed(t *testing.T) {
	scraper := &fakeScraperWriteClient{previewResult: PreviewResult{
		Payload:  []byte(`{"name":"Ada"}`),
		Volatile: []string{"csrf_token"},
	}}
	repo := newFakeWebWriteRepo()
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		// insecure requires the co-flag.
		withWebWrites(config.WebDaemonConfig{Writes: "insecure", InsecureAck: true}),
		withRegistry(loadWebRegistry(t)), // empty allowlist — bypassed under insecure
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://not-listed.test/x"), "p1", []string{"p1"})
	if scraper.previewCount() != 1 {
		t.Fatalf("expected preview to proceed under insecure, calls=%d (%q)", scraper.previewCount(), res.Content)
	}
	rows := repo.createdRows()
	if len(rows) != 1 {
		t.Fatalf("expected 1 stored row, got %d", len(rows))
	}
	if !rows[0].InsecureBypass {
		t.Error("row must be tagged insecure_bypass=true under web.writes=insecure")
	}
	if !strings.Contains(res.Content, rows[0].SubmissionID) {
		t.Errorf("preview result must return the submission_id; got %q", res.Content)
	}
}

// TestWebSubmit_Submit_RejectsExtraArgs — submit must carry ONLY
// submission_id + approval_token; any executable arg is rejected before any
// repo/scraper interaction.
func TestWebSubmit_Submit_RejectsExtraArgs(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s1",
		"approval_token": "tok",
		"url":            "https://claims.airline.test/claim", // illegal on submit
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "only submission_id") {
		t.Errorf("expected extra-args rejection, got %q", res.Content)
	}
	if scraper.submitCount() != 0 || repo.casCount() != 0 {
		t.Error("submit must reject extra args before any repo/scraper interaction")
	}
}

// correctToken is the valid approval token every submit test binds the seeded
// row to (mismatch cases pass a different literal in the tool args directly).
const correctToken = "correct-token"

// seedApprovedRow builds an approved row bound to correctToken and stores it.
func seedApprovedRow(t *testing.T, repo *fakeWebWriteRepo) *persistence.WebWriteAction {
	t.Helper()
	row := &persistence.WebWriteAction{
		SubmissionID:     "s-approved",
		ProjectID:        "p1",
		TargetURL:        "https://claims.airline.test/claim",
		TargetHost:       "claims.airline.test",
		PayloadJSON:      []byte(`{"name":"Ada"}`),
		SelectorBindings: []byte(`{"name":"#name"}`),
		VolatileFields:   []byte(`["csrf_token"]`),
		Status:           "approved",
		DecidedAt:        sql.NullTime{Time: time.Now().UTC(), Valid: true},
	}
	row.ApprovalTokenHash = WebWriteApprovalTokenHash(correctToken, row)
	repo.put(row)
	return row
}

// TestWebSubmit_Submit_TokenHashMismatch — a token whose whole-row hash does not
// match the stored approval hash is rejected; the CAS never fires.
func TestWebSubmit_Submit_TokenHashMismatch(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": "WRONG-token",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "invalid") {
		t.Errorf("expected token-invalid rejection, got %q", res.Content)
	}
	if repo.casCount() != 0 || scraper.submitCount() != 0 {
		t.Error("token mismatch must reject before the CAS and before the scraper submit")
	}
}

// TestWebSubmit_Submit_MutatedRowInvalidatesToken — the whole-row binding: a
// token minted over the original URL is rejected once target_url is mutated (I1).
func TestWebSubmit_Submit_MutatedRowInvalidatesToken(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	row := seedApprovedRow(t, repo)
	// Tamper with the stored URL AFTER the token was bound.
	row.TargetURL = "https://claims.airline.test/attacker-endpoint"
	repo.put(row)
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": "correct-token",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "invalid") {
		t.Errorf("expected mutated-row token rejection, got %q", res.Content)
	}
	if repo.casCount() != 0 {
		t.Error("mutated-row token must reject before the CAS")
	}
}

// TestWebSubmit_Submit_HappyPath — a valid approved token drives the CAS, the
// scraper submit, and the row finalize; the confirmation is returned.
func TestWebSubmit_Submit_HappyPath(t *testing.T) {
	scraper := &fakeScraperWriteClient{submitResult: SubmitResult{
		Status:       "submitted",
		Confirmation: "Claim reference AB-123",
	}}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": "correct-token",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if repo.casCount() != 1 || scraper.submitCount() != 1 {
		t.Fatalf("expected one CAS + one submit, cas=%d submit=%d (%q)", repo.casCount(), scraper.submitCount(), res.Content)
	}
	if !strings.Contains(strings.ToLower(res.Content), "submitted") {
		t.Errorf("expected submitted confirmation, got %q", res.Content)
	}
	// The daemon must pass writes_mode + resolved allowlist into Submit (Task 9).
	sc := scraper.submitCalls[0]
	if sc.WritesMode != "on" {
		t.Errorf("Submit.WritesMode = %q, want on", sc.WritesMode)
	}
	if len(sc.WriteAllowlist) != 1 || sc.WriteAllowlist[0] != "claims.airline.test" {
		t.Errorf("Submit.WriteAllowlist = %v, want [claims.airline.test]", sc.WriteAllowlist)
	}
	got, _ := repo.Get(context.Background(), "s-approved")
	if got.Status != "submitted" {
		t.Errorf("row status = %q, want submitted", got.Status)
	}
}

// TestWebSubmit_Submit_TokenFromStore — operator-chat-driven v1: the assistant
// submits with an EMPTY approval_token arg; the token was delivered daemon-side
// by the inbox approval into the token store. The submit path Takes it (single-
// use), the SAME whole-row hash verification passes, and the submit proceeds.
func TestWebSubmit_Submit_TokenFromStore(t *testing.T) {
	scraper := &fakeScraperWriteClient{submitResult: SubmitResult{
		Status:       "submitted",
		Confirmation: "Claim reference AB-123",
	}}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	store := NewWebWriteTokenStore()
	store.Put("s-approved", correctToken) // the inbox approval delivered it here

	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(store),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	// No approval_token arg — the store supplies it.
	args, _ := json.Marshal(map[string]any{
		"mode":          "submit",
		"submission_id": "s-approved",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if repo.casCount() != 1 || scraper.submitCount() != 1 {
		t.Fatalf("expected one CAS + one submit, cas=%d submit=%d (%q)", repo.casCount(), scraper.submitCount(), res.Content)
	}
	if !strings.Contains(strings.ToLower(res.Content), "submitted") {
		t.Errorf("expected submitted confirmation, got %q", res.Content)
	}
	// Single-use: the store must have surrendered the token exactly once.
	if got, ok := store.Take("s-approved"); ok {
		t.Errorf("token store still holds the token after submit (got %q); Take must have consumed it", got)
	}
}

// TestWebSubmit_Submit_EmptyTokenAndEmptyStore_Refused — empty approval_token
// arg AND no token in the store → refuse before any CAS or scraper call. The
// token store's absence must never silently proceed.
func TestWebSubmit_Submit_EmptyTokenAndEmptyStore_Refused(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(NewWebWriteTokenStore()), // empty store
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":          "submit",
		"submission_id": "s-approved",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "approval_token is required") {
		t.Errorf("expected approval_token-required refusal, got %q", res.Content)
	}
	if repo.casCount() != 0 || scraper.submitCount() != 0 {
		t.Error("an unresolvable token must refuse before the CAS and the scraper submit")
	}
}

// TestWebSubmit_Submit_ExplicitTokenBypassesStore — when the caller DOES supply
// a token (future autonomous mode), the store is not consulted: an explicit
// valid token proceeds even with an empty store, and a stray store token does
// not override the supplied one.
func TestWebSubmit_Submit_ExplicitTokenBypassesStore(t *testing.T) {
	scraper := &fakeScraperWriteClient{submitResult: SubmitResult{Status: "submitted"}}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	store := NewWebWriteTokenStore()
	store.Put("s-approved", "STALE-token-should-not-be-used")
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(store),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": correctToken, // explicit, valid
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if scraper.submitCount() != 1 {
		t.Fatalf("explicit valid token must proceed; submit=%d (%q)", scraper.submitCount(), res.Content)
	}
	// The store token must be untouched (Take not called on the explicit path).
	if got, ok := store.Take("s-approved"); !ok || got != "STALE-token-should-not-be-used" {
		t.Errorf("explicit-token path must not consume the store; store Take = (%q, %v)", got, ok)
	}
}

// TestWebSubmit_Submit_LosesCAS — a second submit after the row is already
// submitting loses the single-winner CAS and refuses without a scraper call.
func TestWebSubmit_Submit_LosesCAS(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	repo.casAlwaysLoses = true // a concurrent winner already claimed it
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": "correct-token",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "already") {
		t.Errorf("expected already-submitting refusal, got %q", res.Content)
	}
	if repo.casCount() != 1 {
		t.Errorf("expected the CAS to be attempted once, got %d", repo.casCount())
	}
	if scraper.submitCount() != 0 {
		t.Error("a lost CAS must not reach the scraper submit")
	}
}

// TestWebSubmit_Submit_ExpiredToken — an approval older than the token TTL is
// refused (fail-closed) and does not reach the CAS.
func TestWebSubmit_Submit_ExpiredToken(t *testing.T) {
	scraper := &fakeScraperWriteClient{}
	repo := newFakeWebWriteRepo()
	row := seedApprovedRow(t, repo)
	row.DecidedAt = sql.NullTime{Time: time.Now().Add(-webWriteTokenTTL - time.Hour), Valid: true}
	repo.put(row)
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	args, _ := json.Marshal(map[string]any{
		"mode":           "submit",
		"submission_id":  "s-approved",
		"approval_token": "correct-token",
	})
	res := te.webSubmit(context.Background(), string(args), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "expired") {
		t.Errorf("expected expiry refusal, got %q", res.Content)
	}
	if repo.casCount() != 0 {
		t.Error("expired token must reject before the CAS")
	}
}

// TestWebSubmit_Preview_BlockReasonRefused — the no-evasion rule: any
// block_reason from the scraper preview refuses and stores nothing.
func TestWebSubmit_Preview_BlockReasonRefused(t *testing.T) {
	scraper := &fakeScraperWriteClient{previewResult: PreviewResult{BlockReason: "captcha"}}
	repo := newFakeWebWriteRepo()
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(strings.ToLower(res.Content), "gate") {
		t.Errorf("expected no-evasion refusal, got %q", res.Content)
	}
	if len(repo.createdRows()) != 0 {
		t.Error("a blocked preview must not persist a pending row")
	}
}

// TestWebSubmit_Preview_ScraperError — a scraper transport error surfaces as a
// human-readable ToolResult, never a Go error.
func TestWebSubmit_Preview_ScraperError(t *testing.T) {
	scraper := &fakeScraperWriteClient{previewErr: errors.New("scraper unreachable")}
	repo := newFakeWebWriteRepo()
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), previewArgs(t, "https://claims.airline.test/claim"), "p1", []string{"p1"})
	if !strings.Contains(res.Content, "scraper unreachable") {
		t.Errorf("scraper error must surface in Content; got %q", res.Content)
	}
}

// TestDispatcherTools_IncludesWebSubmit — the tool must be registered with the
// mode/url/fields/submission_id/approval_token args, and its description must
// NOT mention credentials.
func TestDispatcherTools_IncludesWebSubmit(t *testing.T) {
	var found bool
	var schema, desc string
	for _, tl := range DispatcherTools() {
		if tl.Function.Name == "web_submit" {
			found = true
			schema = string(tl.Function.Parameters)
			desc = tl.Function.Description
			break
		}
	}
	if !found {
		t.Fatal("web_submit tool not registered in DispatcherTools()")
	}
	for _, want := range []string{"mode", "url", "fields", "submission_id", "approval_token"} {
		if !strings.Contains(schema, want) {
			t.Errorf("web_submit schema missing %q; got %s", want, schema)
		}
	}
	for _, banned := range []string{"credential", "password", "secret", "token_hash"} {
		if strings.Contains(strings.ToLower(desc), banned) {
			t.Errorf("web_submit description must not mention credentials; found %q in %q", banned, desc)
		}
	}
}

// TestExecute_DispatchesWebSubmit — the Execute switch routes "web_submit".
func TestExecute_DispatchesWebSubmit(t *testing.T) {
	te := newExecutor(
		withScraperWriteClient(&fakeScraperWriteClient{}),
		withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
	)
	tc := chat.ToolCall{Function: chat.FunctionCall{Name: "web_submit", Arguments: "{}"}}
	res := te.Execute(context.Background(), tc, "p1", []string{"p1"}, 0, "0", nil)
	if strings.HasPrefix(res.Content, "Unknown tool:") {
		t.Errorf("web_submit dispatch missed: %q", res.Content)
	}
}

// A stored preview notifies the operator (supervised web-write design,
// Components.4: Telegram notify-only). Until 2026-09-30 nothing called the
// Telegram notifier, so a pending web-write was announced nowhere; this test
// fails against that code.
func TestWebSubmit_Preview_NotifiesThePendingRow(t *testing.T) {
	scraper := &fakeScraperWriteClient{previewResult: PreviewResult{Payload: []byte(`{"name":"Ada"}`)}}
	repo := newFakeWebWriteRepo()
	var notified []*persistence.WebWriteAction
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "insecure", InsecureAck: true}),
		withRegistry(loadWebRegistry(t)),
		func(te *ToolExecutor) {
			te.webPendingNotify = func(_ context.Context, a *persistence.WebWriteAction) { notified = append(notified, a) }
		},
	)
	te.webSubmit(context.Background(), previewArgs(t, "https://claims.example/x"), "p1", []string{"p1"})
	rows := repo.createdRows()
	if len(rows) != 1 || len(notified) != 1 || notified[0].SubmissionID != rows[0].SubmissionID {
		t.Fatalf("notified = %v for rows %v, want the stored row once", notified, rows)
	}

	// A refused preview (a gate on the page) stores nothing and notifies nothing.
	blocked := &fakeScraperWriteClient{previewResult: PreviewResult{BlockReason: "captcha"}}
	notified = nil
	te2 := newExecutor(withScraperWriteClient(blocked), withWebWriteRepo(newFakeWebWriteRepo()),
		withWebWrites(config.WebDaemonConfig{Writes: "insecure", InsecureAck: true}), withRegistry(loadWebRegistry(t)),
		func(te *ToolExecutor) {
			te.webPendingNotify = func(_ context.Context, a *persistence.WebWriteAction) { notified = append(notified, a) }
		})
	te2.webSubmit(context.Background(), previewArgs(t, "https://claims.example/x"), "p1", []string{"p1"})
	if len(notified) != 0 {
		t.Fatal("a refused preview must not notify")
	}
}

// GitHub #1320 (found by review, 2026-12-24): the approval token was taken from
// the store before the other checks, so a submit refused for a reason that can
// be put right (here: the wrong active project) lost the operator's approval.
func TestWebSubmit_ARefusedSubmitKeepsTheApproval_1320(t *testing.T) {
	repo := newFakeWebWriteRepo()
	row := seedApprovedRow(t, repo)
	row.ProjectID = "another-project"
	repo.put(row)
	store := NewWebWriteTokenStore()
	store.Put("s-approved", correctToken)
	te := newExecutor(
		withScraperWriteClient(&fakeScraperWriteClient{}),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(store),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), `{"mode":"submit","submission_id":"s-approved"}`, "p1", []string{"p1"})
	if !strings.Contains(res.Content, "does not belong") {
		t.Fatalf("expected a refusal, got %q", res.Content)
	}
	if _, ok := store.Take("s-approved"); !ok {
		t.Error("the refused submit used up the approval")
	}
}

// GitHub #1320: a status the daemon does not know, after the scraper ran, says
// nothing about whether the form left. It was recorded as failed and reported
// as "nothing was sent".
func TestWebSubmit_AnUnknownScraperStatusIsNotReportedAsUnsent_1320(t *testing.T) {
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	store := NewWebWriteTokenStore()
	store.Put("s-approved", correctToken)
	te := newExecutor(
		withScraperWriteClient(&fakeScraperWriteClient{submitResult: SubmitResult{Status: "odd", DivergenceReason: "the answer page was HTTP 500"}}),
		withWebWriteRepo(repo),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(store),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), `{"mode":"submit","submission_id":"s-approved"}`, "p1", []string{"p1"})
	if strings.Contains(res.Content, "nothing was sent") || !strings.Contains(res.Content, "unknown state") {
		t.Errorf("got %q", res.Content)
	}
	if !strings.Contains(res.Content, "HTTP 500") {
		t.Errorf("the reason is missing: %q", res.Content)
	}
}

// failingCASRepo refuses the approved -> submitting transition with an error.
type failingCASRepo struct{ *fakeWebWriteRepo }

func (failingCASRepo) CASToSubmitting(context.Context, string) (bool, error) {
	return false, errors.New("database is away")
}

// GitHub #1320 (review-20261224-d755, F3): a store error before the submit ran
// must not use up the approval either.
func TestWebSubmit_AStoreErrorKeepsTheApproval_1320(t *testing.T) {
	repo := newFakeWebWriteRepo()
	seedApprovedRow(t, repo)
	store := NewWebWriteTokenStore()
	store.Put("s-approved", correctToken)
	scraper := &fakeScraperWriteClient{}
	te := newExecutor(
		withScraperWriteClient(scraper),
		withWebWriteRepo(failingCASRepo{repo}),
		withWebWrites(config.WebDaemonConfig{Writes: "on"}),
		withWebWriteTokenStore(store),
		withRegistry(loadWebRegistry(t, "claims.airline.test")),
	)
	res := te.webSubmit(context.Background(), `{"mode":"submit","submission_id":"s-approved"}`, "p1", []string{"p1"})
	if scraper.submitCount() != 0 || !strings.Contains(res.Content, "database is away") {
		t.Fatalf("submits=%d, got %q", scraper.submitCount(), res.Content)
	}
	if _, ok := store.Take("s-approved"); !ok {
		t.Error("the store error used up the approval")
	}
}
