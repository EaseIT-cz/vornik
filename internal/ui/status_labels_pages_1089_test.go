package ui

// GitHub #1089, proposal 4: see status_labels_1089_test.go. Lower because:
// production's tasks are not in CI; fixtures put a task in each renamed
// status.

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func renamedStatusRepo() *mocks.MockTaskRepository {
	tasks := []*persistence.Task{
		{ID: "task_leased", ProjectID: "p1", Status: persistence.TaskStatusLeased},
		{ID: "task_children", ProjectID: "p1", Status: persistence.TaskStatusWaitingForChildren},
		{ID: "task_external", ProjectID: "p1", Status: persistence.TaskStatusAwaitingExternal},
		// A status the console has no word for falls back to sentence case.
		{ID: "task_unknown", ProjectID: "p1", Status: persistence.TaskStatus("SOME_NEW_STATE")},
	}
	return &mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
			return mocks.FilterTasks(tasks, f), nil
		},
		CountByStatusFunc: func(context.Context, string) (map[persistence.TaskStatus]int64, error) {
			return map[persistence.TaskStatus]int64{persistence.TaskStatusLeased: 1, persistence.TaskStatusWaitingForChildren: 1, persistence.TaskStatusAwaitingExternal: 1}, nil
		},
	}
}

// statusPageText drops tags and attribute values, keeping what a person reads.
func statusPageText(html string) string {
	html = regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>`).ReplaceAllString(html, " ")
	return regexp.MustCompile(`<[^>]*>`).ReplaceAllString(html, " ")
}

func TestStatusWordsOnPages_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = renamedStatusRepo()
	for _, path := range []string{"/projects/p1", "/tasks?project_id=p1"} {
		text := statusPageText(getProjectPage(t, srv, path))
		for _, old := range []string{"Leased", "Awaiting ext.", "Awaiting external", "Waiting children", "LEASED", "WAITING_FOR_CHILDREN", "AWAITING_EXTERNAL"} {
			if strings.Contains(text, old) {
				t.Errorf("%s shows the system word %q", path, old)
			}
		}
		for _, plain := range []string{"Starting", "Waiting on subtasks", "Waiting on a reply"} {
			if !strings.Contains(text, plain) {
				t.Errorf("%s does not show %q", path, plain)
			}
		}
		// The constant stays available to an operator, in a title.
		raw := getProjectPage(t, srv, path)
		if !strings.Contains(raw, `title="LEASED"`) {
			t.Errorf("%s does not keep LEASED in a title attribute", path)
		}
		if path == "/tasks?project_id=p1" && !strings.Contains(text, "Some new state") {
			t.Errorf("%s does not render an unknown status in sentence case", path)
		}
	}
}

// The pages that printed a raw status or a system pill now go through the
// label functions.
func TestStatusTemplatesUseLabels_1089(t *testing.T) {
	for file, bad := range map[string][]string{
		"live_now.html":             {`>{{.Status}}<`},
		"diagnostics_overview.html": {`">{{.Status}}</span>`},
		"admin_control_plane.html":  {`DAEMON</span>`, `LIVE-APPLY</span>`, `">{{.Status}}</span>`},
		"tasks.html":                {`"Label" "Leased"`, `"Label" "Awaiting ext."`, `"Label" "Waiting children"`},
		"project_detail.html":       {`>Leased<`, `>Waiting<`},
	} {
		raw, err := os.ReadFile("templates/" + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bad {
			if strings.Contains(string(raw), b) {
				t.Errorf("%s still renders %s", file, b)
			}
		}
	}
}

// The proposal vocabulary, rendered: a daemon-scope draft shows its status
// and scope in words, with the constants in titles.
func TestProposalWordsOnPage_1089(t *testing.T) {
	repo := newProposalRepoUI(t)
	if err := repo.Create(context.Background(), &persistence.ControlPlaneProposal{
		ID: "cp-daemon", Kind: persistence.ProposalKindConfig, BlastRadius: persistence.ProposalScopeDaemon,
		Title: "a daemon change", Status: persistence.ProposalStatusDraft, ProposedBy: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	body := getCPProposals(t, NewServer(WithProposalStore(repo)), "")
	text := statusPageText(body)
	for _, want := range []string{"Draft", "Affects every project"} {
		if !strings.Contains(text, want) {
			t.Errorf("the proposals tab does not show %q", want)
		}
	}
	for _, old := range []string{"DRAFT", "DAEMON"} {
		if regexp.MustCompile(`\b` + old + `\b`).MatchString(text) {
			t.Errorf("the proposals tab shows the system word %q", old)
		}
	}
	if !strings.Contains(body, `title="DRAFT"`) || !strings.Contains(body, `title="DAEMON`) {
		t.Error("the proposal's status and scope constants are not kept in titles")
	}
}

// A filter cell carries one title: its own explanation when it has one,
// else the status constant (code review of proposal 4: two title
// attributes made the browser show "ACTIVE" on the Active cell).
func TestStatusFilterCellOneTitle_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = renamedStatusRepo()
	body := getProjectPage(t, srv, "/tasks?project_id=p1")
	for _, tag := range regexp.MustCompile(`<a [^>]*aria-label="Filter to [^"]*"[^>]*>`).FindAllString(body, -1) {
		if n := strings.Count(tag, " title="); n > 1 {
			t.Errorf("a filter cell has %d title attributes: %s", n, tag)
		}
	}
}
