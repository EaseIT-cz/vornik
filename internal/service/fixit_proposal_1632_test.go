package service

// GitHub #1632 (found at production): the repair chat said that it had proposed
// a higher maxTokens for the reviewer. Control plane had no proposal, the chat
// had no link, and no action of the chat could write a swarm's file. Driven
// through the console, the dispatcher, the SQLite ledger and the apply engine;
// the model is scripted. Design: fix-it-doctor-design.md §5.3c.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/controlplane"
	"vornik.io/vornik/internal/fixitdoctor"
	"vornik.io/vornik/internal/persistence"
)

func roleSetting1632(role, setting, value string) fixitdoctor.ProposedAction {
	return fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindRoleSetting, Label: "Change the role",
		Params: map[string]string{"role": role, "setting": setting, "value": value}}
}

func configKey1632(key, value string) fixitdoctor.ProposedAction {
	return fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindConfigApply, Label: "Change the setting", Params: map[string]string{"key": key, "value": value}}
}

var raiseReviewer1632 = roleSetting1632("worker", "maxTokens", "65536")

func (w *world1440) click(t *testing.T, who, session string) *httptest.ResponseRecorder {
	t.Helper()
	rec := w.post(t, who, "/ui/fixit/failed_task/"+task1440+"/actions/0/apply", url.Values{"session_id": {session}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec
}

func (w *world1440) swarmText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(w.c.ConfigPath), "configs", "swarms", "s.md"))
	require.NoError(t, err)
	return string(b)
}

func TestFixIt1632_TheClickFilesADraftAndOpensIt(t *testing.T) {
	ctx := context.Background()
	w := newWorld1440(t, true)
	before := w.swarmText(t)
	session, page := w.chat(t, "admin", raiseReviewer1632)
	require.Contains(t, page, "Review in Control plane")
	require.NotContains(t, page, "No change is proposed in this answer.")
	require.Empty(t, w.proposals(t), "an answer files nothing by itself")

	rec := w.click(t, "admin", session)
	ps := w.proposals(t)
	require.Len(t, ps, 1)
	href := "/ui/admin/control-plane?section=proposals&proposal=" + ps[0].ID
	require.Equal(t, href, rec.Header().Get("HX-Redirect"))
	require.Contains(t, rec.Body.String(), strings.ReplaceAll(href, "&", "&amp;"), "the chat keeps the link")
	require.Equal(t, persistence.ProposalStatusDraft, ps[0].Status)
	require.Equal(t, persistence.ProposalScopeSwarm, ps[0].BlastRadius)
	require.Equal(t, "fix_it_doctor", ps[0].ProposedBy)
	require.Equal(t, "proj-a", ps[0].ProjectID)
	require.Contains(t, ps[0].Diff, "maxTokens: 65536")
	require.Equal(t, before, w.swarmText(t), "nothing changes before the approval")

	// The same card again opens the same draft.
	require.Equal(t, href, w.click(t, "admin", session).Header().Get("HX-Redirect"))
	require.Len(t, w.proposals(t), 1)

	// Control plane approves and applies it.
	require.NoError(t, w.c.repos.Proposals.SetStatus(ctx, ps[0].ID, persistence.ProposalStatusApproved, "console:admin"))
	require.NoError(t, w.c.newProposalApplier().Apply(ctx, ps[0].ID, "console:admin", true))
	require.Contains(t, w.swarmText(t), "maxTokens: 65536")
}

func TestFixIt1632_OnlyAnAdministratorProposesARoleChange(t *testing.T) {
	for _, who := range []string{"member", "owner"} {
		w := newWorld1440(t, true)
		session, page := w.chat(t, who, raiseReviewer1632)
		require.NotContains(t, page, "/actions/0/apply", who)
		rec := w.click(t, who, session)
		require.Contains(t, rec.Body.String(), "Only an administrator can do this.", who)
		require.Empty(t, rec.Header().Get("HX-Redirect"), who)
		require.Empty(t, w.proposals(t), who)
	}
}

func TestFixIt1632_AnAnswerWithoutAnActionSaysSo(t *testing.T) {
	w := newWorld1440(t, true)
	w.model.content = `{"message":"This gated proposal sets maxTokens to 65,536.","resolved":false}`
	rec := w.post(t, "admin", "/ui/fixit/failed_task/"+task1440+"/message", url.Values{"project": {"proj-a"}, "message": {"Create a proposal"}})
	require.Contains(t, rec.Body.String(), "No change is proposed in this answer.")
}

func TestFixIt1632_AnImpossibleChangeIsRefusedInTheAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		action fixitdoctor.ProposedAction
		says   string
	}{
		"no such role":    {roleSetting1632("reviewer", "maxTokens", "65536"), "Its roles: worker."},
		"not a number":    {roleSetting1632("worker", "maxTokens", "lots"), "must be a whole number"},
		"too large":       {roleSetting1632("worker", "maxTokens", "99999999"), "must be a whole number"},
		"unknown model":   {roleSetting1632("worker", "model", "made-up"), "has no price for a model"},
		"no such setting": {configKey1632("chat.tiemout", "45s"), "has no setting"},
		"a list":          {configKey1632("chat.timeout", "[a, b]"), "a single value only"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld1440(t, true)
			_, page := w.chat(t, "admin", tc.action)
			require.Contains(t, page, "This change cannot be proposed: ")
			require.Contains(t, page, tc.says)
			require.NotContains(t, page, "/actions/0/apply")
		})
	}
}

// The answer of a member's chat must not become a way to read the
// configuration by guessing; an administrator's click says it.
func TestFixIt1632_OnlyTheClickSaysThatAValueIsSetAlready(t *testing.T) {
	w := newWorld1440(t, true)
	same := configKey1632("chat.timeout", "10s")
	_, page := w.chat(t, "member", same)
	require.NotContains(t, page, "already")
	session, _ := w.chat(t, "admin", same)
	require.Contains(t, w.click(t, "admin", session).Body.String(), "This is the current value already.")
	require.Empty(t, w.proposals(t))
}

// A draft waits, so the file can change under it. Applying it then would write
// the old file back.
func TestFixIt1632_AStaleDraftIsNotApplied(t *testing.T) {
	ctx := context.Background()
	w := newWorld1440(t, true)
	session, _ := w.chat(t, "admin", setTimeout1440)
	w.click(t, "admin", session)
	id := w.proposals(t)[0].ID
	edited := config1440 + "log:\n  level: debug\n"
	require.NoError(t, os.WriteFile(w.c.ConfigPath, []byte(edited), 0o600))
	require.NoError(t, w.c.repos.Proposals.SetStatus(ctx, id, persistence.ProposalStatusApproved, "console:admin"))
	require.ErrorIs(t, w.c.newProposalApplier().Apply(ctx, id, "console:admin", true), controlplane.ErrStaleBase)
	require.Equal(t, edited, w.configText(t))
}

func TestFixIt1632_AValueKeepsItsType(t *testing.T) {
	for _, tc := range []struct{ key, value, line string }{
		{"memory.enabled", "true", "enabled: true"},
		{"chat.max_tokens", "4096", "max_tokens: 4096"},
		{"chat.timeout", "45s", "timeout: 45s"},
	} {
		w := newWorld1440(t, true)
		session, page := w.chat(t, "admin", configKey1632(tc.key, tc.value))
		require.NotContains(t, page, "cannot be proposed", tc.key)
		w.click(t, "admin", session)
		require.Contains(t, w.proposals(t)[0].ApplyContent, tc.line)
	}
}
