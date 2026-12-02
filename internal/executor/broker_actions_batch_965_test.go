package executor

// GitHub #965 (github-app-channel design, "Phase 2b", "Slice 4 staging"): a
// batch proposal of the daemon tool forge.close_issue stages one row per
// valid item, under distinct kinds, checked by the daemon.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type batchBrokerActions struct {
	fakeBrokerActions
	existing []*persistence.BrokerAction // rows already in the store
}

func (f *batchBrokerActions) ListKindPrefixSince(_ context.Context, project, prefix string, since time.Time, _ int) ([]*persistence.BrokerAction, error) {
	var out []*persistence.BrokerAction
	for _, a := range f.existing {
		if a.ProjectID == project && strings.HasPrefix(a.ActionKind, prefix) && !a.CreatedAt.Before(since) {
			out = append(out, a)
		}
	}
	return out, nil
}

type groomResolver struct {
	wf *registry.Workflow
	p  *registry.Project
}

func (r groomResolver) GetProject(id string) *registry.Project {
	if r.p != nil && r.p.ID == id {
		return r.p
	}
	return nil
}
func (r groomResolver) GetSwarm(string) *registry.Swarm { return nil }
func (r groomResolver) GetWorkflow(id string) *registry.Workflow {
	if r.wf.ID == id {
		return r.wf
	}
	return nil
}

func groomWorkflow(t *testing.T) *registry.Workflow {
	t.Helper()
	wf := &registry.Workflow{ID: "issue-triage", Proposes: []registry.BrokerProposal{{
		Action: "forge_close_issue", Tool: registry.DaemonToolForgeCloseIssue, Output: "close-proposals.json",
		Batch: true, MaxArgsBytes: 32768, ApprovalTTL: "168h",
	}}}
	if err := registry.ValidateDaemonProposalsForTest(wf); err != nil { // fills in the daemon schema
		t.Fatalf("the grooming proposal must load: %v", err)
	}
	return wf
}

func groomProject() *registry.Project {
	return &registry.Project{ID: "hk", Forge: registry.ProjectForge{Provider: "github", GitHub: registry.ProjectGitHub{Repo: "o/r"},
		Issues: registry.ProjectForgeIssues{Repos: []string{"o/r", "o/s"}, CloseBatchesEnabled: true, MaxCloseProposalsPerRun: 3}}}
}

func batchExecutor(t *testing.T, file string, p *registry.Project, existing ...*persistence.BrokerAction) (*Executor, *batchBrokerActions) {
	t.Helper()
	e, _, _, _, _ := setup()
	e.workflows = groomResolver{wf: groomWorkflow(t), p: p}
	path := filepath.Join(t.TempDir(), "close-proposals.json")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	e.artifactRepo = &listArtifacts{arts: []*persistence.Artifact{{ID: "a1", Name: "close-proposals-20261130-ab12.json",
		ArtifactClass: persistence.ArtifactClassOutput, StoragePath: path, CreatedAt: time.Now()}}}
	e.artifactStore = nil
	fake := &batchBrokerActions{existing: existing}
	e.brokerActions = fake
	return e, fake
}

func stageBatch(t *testing.T, e *Executor) {
	t.Helper()
	if err := e.stageBrokerActions(context.Background(), &persistence.Task{ID: "t1", ProjectID: "hk"},
		&persistence.Execution{ID: "x1", WorkflowID: "issue-triage"}); err != nil {
		t.Fatal(err)
	}
}

func kinds(rows []*persistence.BrokerAction) map[string]string {
	out := map[string]string{}
	for _, r := range rows {
		out[r.ActionKind] = r.Status
	}
	return out
}

func TestBatch965_OneRowPerValidItemUnderDistinctKinds(t *testing.T) {
	file := `{"action":"forge_close_issue","items":[
	 {"repo":"o/r","issue":12,"reason":"completed","sha":"abc1234","comment":"Shipped in abc1234."},
	 {"repo":"o/s","issue":12,"reason":"not_planned","comment":"Obsolete: the module was removed."},
	 {"repo":"o/r","issue":13,"reason":"duplicate","duplicate_of":12,"comment":"Same defect as #12."}]}`
	e, fake := batchExecutor(t, file, groomProject())
	stageBatch(t, e)
	if len(fake.staged) != 3 {
		t.Fatalf("staged %d rows, want 3: %v", len(fake.staged), kinds(fake.staged))
	}
	seen := map[string]bool{}
	for _, r := range fake.staged {
		if r.Status != persistence.BrokerActionStaged || r.Tool != registry.DaemonToolForgeCloseIssue || !strings.HasPrefix(r.ActionKind, "forge_close_issue_12_") && !strings.HasPrefix(r.ActionKind, "forge_close_issue_13_") {
			t.Fatalf("row %+v", r)
		}
		if seen[r.ActionKind] {
			t.Fatalf("two rows share kind %s: the same issue number in two repos must stay distinct", r.ActionKind)
		}
		seen[r.ActionKind] = true
		if !strings.Contains(string(r.ArgsJSON), `"issue":`) || r.ArgsSHA256 == "" {
			t.Fatalf("each row's args are its canonical item, hashed: %s", r.ArgsJSON)
		}
	}
}

func TestBatch965_FailingItemsBecomeTerminalRows(t *testing.T) {
	file := `{"action":"forge_close_issue","items":[
	 {"repo":"o/r","issue":0,"reason":"completed","comment":"x"},
	 {"repo":"o/elsewhere","issue":4,"reason":"completed","comment":"x"},
	 {"repo":"o/r","issue":5,"reason":"duplicate","duplicate_of":5,"comment":"x"}]}`
	e, fake := batchExecutor(t, file, groomProject())
	stageBatch(t, e)
	if len(fake.staged) != 3 {
		t.Fatalf("staged %v", kinds(fake.staged))
	}
	for _, r := range fake.staged {
		if r.Status != persistence.BrokerActionProposalInvalid {
			t.Fatalf("an invalid item must be a terminal proposal_invalid row: %s %s", r.ActionKind, r.Status)
		}
	}
	if _, ok := kinds(fake.staged)["forge_close_issue_invalid_0"]; !ok {
		t.Fatalf("an item whose issue is invalid takes the indexed invalid kind: %v", kinds(fake.staged))
	}
}

func TestBatch965_FileRefusals(t *testing.T) {
	item := `{"repo":"o/r","issue":%d,"reason":"completed","comment":"x"}`
	over := `{"action":"forge_close_issue","items":[` + strings.Join([]string{
		strings.Replace(item, "%d", "1", 1), strings.Replace(item, "%d", "2", 1),
		strings.Replace(item, "%d", "3", 1), strings.Replace(item, "%d", "4", 1)}, ",") + `]}`
	t.Run("over the cap stages one refusal row", func(t *testing.T) {
		e, fake := batchExecutor(t, over, groomProject())
		stageBatch(t, e)
		if len(fake.staged) != 1 || fake.staged[0].ActionKind != "forge_close_issue" || fake.staged[0].Status != persistence.BrokerActionProposalInvalid {
			t.Fatalf("staged %v", kinds(fake.staged))
		}
	})
	t.Run("close batches off stages one refusal row", func(t *testing.T) {
		p := groomProject()
		p.Forge.Issues.CloseBatchesEnabled = false
		e, fake := batchExecutor(t, `{"action":"forge_close_issue","items":[`+strings.Replace(item, "%d", "1", 1)+`]}`, p)
		stageBatch(t, e)
		if len(fake.staged) != 1 || fake.staged[0].Status != persistence.BrokerActionProposalInvalid {
			t.Fatalf("staged %v", kinds(fake.staged))
		}
	})
	t.Run("dry_run stages nothing", func(t *testing.T) {
		p := groomProject()
		p.Forge.Issues.DryRun = true
		e, fake := batchExecutor(t, `{"action":"forge_close_issue","items":[`+strings.Replace(item, "%d", "1", 1)+`]}`, p)
		stageBatch(t, e)
		if len(fake.staged) != 0 {
			t.Fatalf("staged %v", kinds(fake.staged))
		}
	})
}

// The 4-week wait is the daemon's: an item whose (repo, issue) had a close
// row of any status in the last 28 days is skipped as a terminal row.
func TestBatch965_FourWeekWait(t *testing.T) {
	file := `{"action":"forge_close_issue","items":[
	 {"repo":"o/r","issue":12,"reason":"completed","comment":"x"},
	 {"repo":"o/r","issue":13,"reason":"completed","comment":"x"}]}`
	old := func(issue string, age time.Duration, status string) *persistence.BrokerAction {
		n := 12
		if issue == "13" {
			n = 13
		}
		return &persistence.BrokerAction{ProjectID: "hk", Tool: registry.DaemonToolForgeCloseIssue, ActionKind: closeItemKind("forge_close_issue", "O/R", n), // case differs: the kind lowercases the repo
			ArgsJSON: []byte(`{"issue":` + issue + `,"repo":"o/r"}`), Status: status, CreatedAt: time.Now().Add(-age)}
	}
	e, fake := batchExecutor(t, file, groomProject(),
		old("12", 20*24*time.Hour, persistence.BrokerActionRejected), // inside 4 weeks: skip
		old("13", 30*24*time.Hour, persistence.BrokerActionExpired))  // past 4 weeks: stage
	stageBatch(t, e)
	got := map[string]string{}
	for _, r := range fake.staged {
		got[strings.SplitN(strings.TrimPrefix(r.ActionKind, "forge_close_issue_"), "_", 2)[0]] = r.Status
	}
	if got["12"] != persistence.BrokerActionProposalInvalid || got["13"] != persistence.BrokerActionStaged {
		t.Fatalf("issue 12 (proposed 20 days ago) must be skipped and 13 (30 days ago) staged: %v", got)
	}
}

// Review bf50 F1/F2: a document with no items, or with content after it,
// is refused visibly (one refusal row), never staged silently as nothing.
func TestBatch965_EmptyOrTrailingDocumentIsRefused(t *testing.T) {
	for name, file := range map[string]string{
		"no items":         `{"action":"forge_close_issue"}`,
		"empty items":      `{"action":"forge_close_issue","items":[]}`,
		"trailing content": `{"action":"forge_close_issue","items":[{"repo":"o/r","issue":1,"reason":"completed","comment":"x"}]} {"action":"forge_close_issue"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, fake := batchExecutor(t, file, groomProject())
			stageBatch(t, e)
			if len(fake.staged) != 1 || fake.staged[0].ActionKind != "forge_close_issue" || fake.staged[0].Status != persistence.BrokerActionProposalInvalid {
				t.Fatalf("staged %v", kinds(fake.staged))
			}
		})
	}
}

// Review bf50 suggestion 4: the bare refusal row and invalid_<i> rows match
// no item, so they never hold an issue back from being proposed.
func TestBatch965_RefusalRowsDoNotCountForTheWait(t *testing.T) {
	file := `{"action":"forge_close_issue","items":[{"repo":"o/r","issue":12,"reason":"completed","comment":"x"}]}`
	day := 24 * time.Hour
	e, fake := batchExecutor(t, file, groomProject(),
		&persistence.BrokerAction{ProjectID: "hk", ActionKind: "forge_close_issue", Status: persistence.BrokerActionProposalInvalid, CreatedAt: time.Now().Add(-day)},
		&persistence.BrokerAction{ProjectID: "hk", ActionKind: "forge_close_issue_invalid_0", Status: persistence.BrokerActionProposalInvalid, CreatedAt: time.Now().Add(-day)})
	stageBatch(t, e)
	if len(fake.staged) != 1 || fake.staged[0].Status != persistence.BrokerActionStaged {
		t.Fatalf("staged %v", kinds(fake.staged))
	}
}
