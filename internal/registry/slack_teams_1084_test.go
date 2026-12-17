package registry

import (
	"strings"
	"testing"
)

// GitHub #1084 (slack-channel-continuity.md, amendment 2026-12-11): two
// projects on one Slack team must never serve the same Slack channel. The
// rule sits in validateConfigSet, which boot and every reload run.
func slackSet(projects ...*Project) *ConfigSet {
	cs := &ConfigSet{projects: map[string]*Project{}, swarms: map[string]*Swarm{"s": {ID: "s"}},
		workflows: map[string]*Workflow{"w": {ID: "w"}}}
	for _, p := range projects {
		p.SwarmID, p.DefaultWorkflowID = "s", "w"
		cs.projects[p.ID] = p
	}
	return cs
}

func slackProject(id, team string, unlisted bool, channels ...string) *Project {
	return &Project{ID: id, Slack: ProjectSlack{TeamID: team, SigningSecretEnv: "S_" + id,
		ChannelAllowlist: channels, SenderAllowlist: []string{"U1"}, AllowUnlistedSenders: unlisted}}
}

func TestValidateConfigSet1084_SharedSlackTeam(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  *ConfigSet
		want string // "" = valid
	}{
		{"disjoint channels load", slackSet(slackProject("a", "T1", false, "C1"), slackProject("b", "T1", false, "C2")), ""},
		{"DMs only on both load", slackSet(slackProject("a", "T1", false), slackProject("b", "T1", false)), ""},
		{"different teams may overlap", slackSet(slackProject("a", "T1", true, "C1"), slackProject("b", "T2", true, "C1")), ""},
		{"one channel on both is refused", slackSet(slackProject("a", "T1", false, "C1"), slackProject("b", "T1", false, "C1", "C2")), "channel 'C1' is in both"},
		{"allow_unlisted_senders on a shared team is refused", slackSet(slackProject("a", "T1", true), slackProject("b", "T1", false)), "allow_unlisted_senders"},
		// GitHub #1108 item 8: a blank team_id leaves Slack disabled
		// (ProjectSlack.Enabled), so two such projects are never grouped as
		// team '' and never get the confusing "team '' is shared" error.
		{"blank team_id on both is not a shared team (#1108 item 8)", slackSet(slackProject("a", " ", true, "C1"), slackProject("b", "", true, "C1")), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfigSet(tc.set)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("want valid, got %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("want an error saying %q, got %v", tc.want, err)
			}
		})
	}
}
