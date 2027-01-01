package executor

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1137: a close proposed in a GitLab sub-group was staged as invalid.
// On GitHub such a path stays invalid, whatever a project lists.
func TestBatch1137_ASubGroupIsARepositoryOnGitLabOnly(t *testing.T) {
	file := `{"action":"forge_close_issue","items":[
	 {"repo":"acme/team/app","issue":12,"reason":"completed","sha":"abc1234","comment":"Shipped in abc1234."},
	 {"repo":"acme/team/other","issue":13,"reason":"completed","comment":"x"},
	 {"repo":"acme/../app","issue":14,"reason":"completed","comment":"x"}]}`
	for provider, want := range map[string]string{"gitlab": persistence.BrokerActionStaged, "github": persistence.BrokerActionProposalInvalid} {
		p := groomProject()
		p.Forge.Provider, p.Forge.GitHub.Repo, p.Forge.Issues.Repos = provider, "", []string{"acme/team/app"}
		e, fake := batchExecutor(t, file, p)
		stageBatch(t, e)
		if len(fake.staged) != 3 || fake.staged[0].Status != want {
			t.Fatalf("%s: %v, want the first %s", provider, kinds(fake.staged), want)
		}
		for _, r := range fake.staged[1:] {
			if r.Status != persistence.BrokerActionProposalInvalid {
				t.Fatalf("%s: a repository outside the list was staged: %v", provider, kinds(fake.staged))
			}
		}
	}
}
