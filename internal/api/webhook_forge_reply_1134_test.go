package api

// GitHub #1134 (forge-provider-design.md §10.3a): an @mention that names no
// command becomes a task on the source's reply_workflow_id, behind the same
// bot and trust gates as a command (review f6f6 B1, B2), and never touches
// the review coordinator.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence/mocks"
)

func mentionJob() forgeapi.ForgeJob {
	return forgeapi.ForgeJob{
		Provider: forgeapi.ProviderGitLab, Repo: "acme/team/app", Number: 3,
		Action: forgeapi.ActionMention, Command: forgeapi.CommandReply, OnDemand: true,
		AuthorID: 5, AuthorIsTrusted: true, ThreadID: "d1",
		CommentBody: "@vornik what does this change?",
	}
}

func serveReply(t *testing.T, source string, job forgeapi.ForgeJob) (*httptest.ResponseRecorder, *mocks.MockTaskRepository, *stubCoordinator, *mockWebhookEventRepo) {
	t.Helper()
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	events := &mockWebhookEventRepo{}
	coord := &stubCoordinator{}
	server := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(taskRepo), WithProjectRegistry(reg),
		WithWebhookEventRepository(events), WithForgeClassifier(stubClassifier{job: job}), WithForgeReviewCoordinator(coord))
	project := reg.GetProject("project-1")
	src, ok := findWebhookSource(project, source)
	require.True(t, ok)
	rec := httptest.NewRecorder()
	server.enqueueVerifiedWebhook(context.Background(), rec, project, src, []byte(`{"id":"evt-r"}`), "d-r")
	return rec, taskRepo, coord, events
}

func TestReply_TrustedMentionRunsTheReplyWorkflow_1134(t *testing.T) {
	for _, onMR := range []bool{true, false} {
		job := mentionJob()
		job.IsChangeRequest = onMR
		rec, tasks, coord, _ := serveReply(t, "gl-replies", job)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		require.Equal(t, 1, tasks.CallCount.Create)
		created := tasks.LastCall.Task
		require.NotNil(t, created.WorkflowID)
		assert.Equal(t, "wf-1", *created.WorkflowID)
		// The question reaches the agent even without forward_payload.
		assert.Contains(t, string(created.Payload), "review it")
		assert.Empty(t, coord.claimed, "a reply must not take the review claim")
		assert.Equal(t, forgeapi.ForgeJob{}, coord.sawJob, "a reply must not reach the review coordinator")
	}
}

func TestReply_Gates_1134(t *testing.T) {
	for name, c := range map[string]struct {
		source string
		edit   func(*forgeapi.ForgeJob)
		reason string
	}{
		"untrusted author":      {"gl-replies", func(j *forgeapi.ForgeJob) { j.AuthorIsTrusted = false }, "author_untrusted"},
		"a bot, even trusted":   {"gl-replies", func(j *forgeapi.ForgeJob) { j.AuthorIsBot = true }, "bot_authored"},
		"no reply workflow":     {"gitlab", func(*forgeapi.ForgeJob) {}, "no_reply_workflow"},
		"untrusted on an issue": {"gl-replies", func(j *forgeapi.ForgeJob) { j.AuthorIsTrusted = false; j.IsChangeRequest = false }, "author_untrusted"},
	} {
		job := mentionJob()
		c.edit(&job)
		rec, tasks, _, events := serveReply(t, c.source, job)
		if rec.Code != http.StatusOK || tasks.CallCount.Create != 0 || !strings.Contains(rec.Body.String(), c.reason) {
			t.Errorf("%s: %d %s, %d tasks", name, rec.Code, rec.Body.String(), tasks.CallCount.Create)
			continue
		}
		if len(events.events) == 0 || events.events[len(events.events)-1].ErrorCode != c.reason {
			t.Errorf("%s: not recorded as %s", name, c.reason)
		}
	}
}

var _ = json.Marshal
