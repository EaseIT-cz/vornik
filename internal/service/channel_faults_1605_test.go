package service

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1605: one project's faulty channel stopped the whole daemon
// (production, 2026-12-28 16:29). It is off now, and off is closed: nobody
// else gets its messages or sends in its place.

func offIDs(t *testing.T, c *Container, kind string, err error) []string {
	t.Helper()
	require.NoError(t, c.channelsOff(kind, err))
	require.NoError(t, c.channelsOff(kind, err)) // the start builds them twice
	var ids []string
	for _, f := range c.channelFaults {
		ids = append(ids, f.projectID())
	}
	return ids
}

func TestChannelOff1605_Slack(t *testing.T) {
	t.Setenv("S1605_SIGN", "sign")
	t.Setenv("S1605_SAME", "same-app")
	build := func(ps ...*registry.Project) ([]*registry.Project, []string) {
		channels, picked, err := buildSlackChannels(ps, slack.VoiceProviders{}, zerolog.Nop())
		require.Len(t, channels, len(picked))
		return picked, offIDs(t, &Container{}, "slack", err)
	}
	good := projectWithSlack("good", "T1", "S1605_SIGN", "")
	picked, off := build(projectWithSlack("broken", "T2", "S1605_UNSET", ""), good)
	require.Equal(t, []*registry.Project{good}, picked)
	require.Equal(t, []string{"broken"}, off)

	// One app on two projects: nobody can say whose an event is.
	picked, off = build(projectWithSlack("a", "T1", "S1605_SAME", ""), good, projectWithSlack("b", "T1", "S1605_SAME", ""))
	require.Equal(t, []*registry.Project{good}, picked)
	require.Equal(t, []string{"a", "b"}, off)
}

func TestChannelOff1605_TwoProjectsOnOneMailbox(t *testing.T) {
	t.Setenv("E1605", "secret")
	a, b, other := buildEmailProject("a", "E1605"), buildEmailProject("b", "E1605"), buildEmailProject("other", "E1605")
	a.Email.IMAPUsername, b.Email.IMAPUsername, other.Email.IMAPUsername = "inbox@example.com", "Inbox@example.com", "someone-else"
	_, picked, err := buildEmailChannels([]*registry.Project{a, b, other}, nil, "", nil, nil, zerolog.Nop())
	require.Equal(t, []*registry.Project{other}, picked)
	require.Equal(t, []string{"a", "b"}, offIDs(t, &Container{}, "email", err))
	require.NotContains(t, err.Error(), "example.com", "a reason names settings, not values")
}

// With one project left of two, an event of the one that is off must not reach
// the other: the App's secret is the same, so the signature does not tell.
func TestChannelOff1605_GitHubKeepsRoutingByInstallation(t *testing.T) {
	t.Setenv("GH_TEST_SECRET", "shhh")
	pem := writePEM(t, t.TempDir()+"/key.pem")
	project := func(id string, installation int64) *registry.Project {
		p := inboundOnlyProject(id)
		p.GitHubApp.AppID, p.GitHubApp.InstallationID, p.GitHubApp.PrivateKeyPath = 1, installation, pem
		p.GitHubApp.TaskLabels = []string{"vornik"}
		return p
	}
	var got []string
	creator := func(p *registry.Project) github.TaskCreator { return recordingCreator1605{p.ID, &got} }
	deliver := func(ch *github.Channel, id string, installation string) {
		body := `{"action":"labeled","label":{"name":"vornik"},"installation":{"id":` + installation + `},"repository":{"full_name":"acme/api"},"sender":{"login":"u"},"issue":{"number":1,"title":"t","body":"b","labels":[{"name":"vornik"}]}}`
		ch.HandleWebhook(httptest.NewRecorder(), signedReq("shhh", "issues", id, []byte(body)))
	}
	good, broken := project("good", 100), project("broken", 200)
	broken.GitHubApp.PrivateKeyPath = "/does/not/exist.pem"
	ch, picked, err := buildGitHubChannelWithTaskCreator([]*registry.Project{broken, good}, creator, zerolog.Nop())
	require.Equal(t, []*registry.Project{good}, picked)
	require.Equal(t, []string{"broken"}, offIDs(t, &Container{}, "github_app", err))
	deliver(ch, "d1", "200")
	require.Empty(t, got, "an event of the project that is off reached another project")
	deliver(ch, "d2", "100")
	require.Equal(t, []string{"good"}, got)

	// A project without an installation id beside another one took everything.
	_, picked, err = buildGitHubChannelWithTaskCreator([]*registry.Project{project("zero", 0), good}, creator, zerolog.Nop())
	require.Equal(t, []*registry.Project{good}, picked)
	require.Equal(t, []string{"zero"}, offIDs(t, &Container{}, "github_app", err))
}

type recordingCreator1605 struct {
	project string
	got     *[]string
}

func (r recordingCreator1605) Create(context.Context, github.TaskCreationEvent) error {
	*r.got = append(*r.got, r.project)
	return nil
}

// The registered App keeps its own channel when each hand-made project is off.
func TestChannelOff1605_TheRegisteredAppStays(t *testing.T) {
	p := handMade975(t, "hand", 22, "GH_1605", "secret-hand") // 22 is registered
	ch, picked, err := buildGitHubChannelRegistered([]*registry.Project{p}, nil, nil, zerolog.Nop(), registered975())
	require.NotNil(t, ch)
	require.Empty(t, picked)
	require.Equal(t, []string{"hand"}, offIDs(t, &Container{}, "github_app", err))
	require.Equal(t, 200, ping975(ch, "secret-reg-22", "22"))
}

// "The only app on the team" was used without asking whose the session is.
func TestChannelOff1605_AnotherProjectsBotDoesNotSend(t *testing.T) {
	c, _, chB := twoApps1119(t)
	offProject := c.SlackProjects[0]
	c.SlackChannels, c.SlackProjects = c.SlackChannels[1:], c.SlackProjects[1:]
	c.channelFaults = channelFaults{{"slack", offProject, context.Canceled}}
	r := &containerChannelResolver{c: c}
	if got := r.ResolveChannelForSession("slack", "T1119/D_OWNED_A#main"); got != nil {
		t.Fatalf("a message of the project that is off goes through another project's bot: %v", got)
	}
	if got := r.ResolveChannelForSession("slack", "T1119/D_OWNED_B#main"); got != conversation.Channel(chB) {
		t.Fatalf("the healthy project's own session resolved to %v", got)
	}
}

func TestChannelOff1605_AnotherProjectsMailboxDoesNotSend(t *testing.T) {
	t.Setenv("E1605", "secret")
	audit := &threadAudit1605{project: "good"}
	good, broken := buildEmailProject("good", "E1605"), buildEmailProject("broken", "E1605_UNSET")
	channels, picked, err := buildEmailChannels([]*registry.Project{broken, good}, nil, "", nil, nil, zerolog.Nop())
	c := &Container{EmailChannels: channels, EmailProjects: picked, repos: &storage.Repositories{ChatAudit: audit}}
	require.Equal(t, []string{"broken"}, offIDs(t, c, "email", err))
	require.Same(t, channels[0], c.emailChannelForSession("<m@x>"))
	audit.project = "broken"
	require.Equal(t, (*email.Channel)(nil), c.emailChannelForSession("<m@x>"))
	c.channelFaults = nil // as before without a fault: the first mailbox
	require.Same(t, channels[0], c.emailChannelForSession("<m@x>"))
}

type threadAudit1605 struct {
	persistence.ChatAuditRepository
	project string
}

func (a *threadAudit1605) List(context.Context, persistence.ChatAuditFilter) ([]*persistence.ChatAuditEntry, error) {
	return []*persistence.ChatAuditEntry{{ProjectID: a.project, UserID: "email:u@example.com"}}, nil
}

func TestChannelOff1605_TheDoctorsCount(t *testing.T) {
	c := &Container{GitHubProjects: []*registry.Project{{ID: "g"}}, channelFaults: channelFaults{{"slack", &registry.Project{ID: "p"}, context.Canceled}}}
	running, off := c.projectChannels()
	require.Equal(t, 1, running)
	require.Len(t, off, 1)
	require.True(t, off[0].Project == "p" && off[0].Channel == "slack" && strings.Contains(off[0].Reason, "canceled"), "%+v", off)
}
