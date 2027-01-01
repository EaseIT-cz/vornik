package service

// GitHub #1440 (found at review, observed at production): the repair chat
// checked who may use a CHAT, not who may take an ACTION. A project member with
// a failed task of their project could apply a config_apply the model proposed,
// and the daemon's config.yaml changed with the member recorded as approver;
// config_apply_gate, the rollback and set_secret were open in the same way.
// Design: fix-it-doctor-design.md, Amendment 2026-12-26 (#1440).
//
// The proof drives the production parts: api.AuthMiddleware, the console's
// handler, the dispatcher as the container wires it, the SQLite ledger and the
// apply engine. Only the model is scripted. config.yaml is in a temp dir.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/fixitdoctor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/projectdoctor"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/storage"
	"vornik.io/vornik/internal/ui"
	"vornik.io/vornik/internal/version"
)

const (
	config1440     = "chat:\n  timeout: 10s\n"
	task1440       = "task_failed_a"
	sharedName1440 = "SHARED_TOKEN"
)

type session1440 struct {
	role     string
	projects []string
}

// sessions1440 answers a cookie with its session, as the session backend does.
type sessions1440 map[string]session1440

func (sessions1440) Name() string { return "session" }
func (b sessions1440) Authenticate(_ context.Context, cred auth.Credential) (*auth.Identity, error) {
	s, ok := b[cred.SessionToken]
	if !ok {
		return nil, auth.ErrNoCredential
	}
	return &auth.Identity{Subject: "user:" + cred.SessionToken, Projects: s.projects,
		Extra: map[string]any{auth.ExtraSessionRole: s.role, auth.ExtraSessionID: "s-" + cred.SessionToken, auth.ExtraSessionUserID: cred.SessionToken}}, nil
}

type world1440 struct {
	c       *Container
	model   *fakeWizardChatProvider
	console http.Handler
	db      *sqlite.DB
}

// newWorld1440 has two projects that declare the same secret and one failed
// task of proj-a.
func newWorld1440(t *testing.T, authEnabled bool) *world1440 {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config1440), 0o600))
	db := sqlitetest.Memory(t)
	model := &fakeWizardChatProvider{}
	tree := map[string]string{
		"swarms/s.md":    "---\nswarmId: s\nroles:\n  - name: worker\n    runtime:\n      image: img:1\n---\n",
		"workflows/w.md": "---\nworkflowId: w\nentrypoint: go\nsteps:\n  go:\n    type: agent\n    role: worker\n    on_success: done\n    on_fail: failed\nterminals:\n  done:\n    status: COMPLETED\n  failed:\n    status: FAILED\n---\n\n## Prompts\n\n### go\n\nGo.\n",
	}
	for _, id := range []string{"proj-a", "proj-b"} {
		tree["projects/"+id+".yaml"] = "projectId: " + id + "\nswarmId: s\ndefaultWorkflowId: w\npermissions:\n  secrets: [" + sharedName1440 + "]\n"
	}
	for name, text := range tree {
		file := filepath.Join(dir, "configs", name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(filepath.Join(dir, "configs")))
	adminCfg := config.AdminConfig{Enabled: true, AllowedKeys: []string{"admin-key"}}
	c := &Container{
		Logger: zerolog.Nop(), ConfigPath: path, Config: &config.Config{Admin: adminCfg},
		ChatClient: model, edition: version.EditionEnterprise, Registry: reg,
		repos: &storage.Repositories{
			Tasks: sqlite.NewTaskRepository(db.DB), FixItSessions: sqlite.NewFixItSessionRepository(db.DB),
			Proposals: sqlite.NewProposalRepository(db.DB), AgentSecrets: sqlite.NewAgentSecretRepository(db.DB),
		},
	}
	require.NoError(t, c.repos.Tasks.Create(context.Background(), &persistence.Task{
		ID: task1440, ProjectID: "proj-a", Status: persistence.TaskStatusFailed, CreationSource: persistence.TaskCreationSourceUser, MaxAttempts: 1}))

	secrets := projectdoctor.StoreSecrets{Writer: c.newOperatorCredentials(), Lookup: c.secretSource()}
	doctor := projectdoctor.New(projectdoctor.Deps{Registry: reg, Secrets: secrets, SecretWriter: secrets})
	srv := ui.NewServer(ui.WithFixItDoctor(buildFixItDoctorOrNil(c, doctor)), ui.WithFixItSessionReader(c.repos.FixItSessions),
		ui.WithOperatorCapability(adminCfg), ui.WithProjectDoctor(doctor), ui.WithProjectRegistry(reg), ui.WithTaskRepository(c.repos.Tasks))
	c.uiServer.Store(srv)
	h := wrapUIAdminGate(zerolog.Nop(), adminCfg, srv.Handler())
	h = api.AuthMiddleware(api.AuthConfig{Enabled: authEnabled, SessionBackend: sessions1440{
		"member": {auth.RoleUser, []string{"proj-a"}},
		"owner":  {auth.RoleTenantAdmin, []string{"*"}},
		"admin":  {"admin", []string{"*"}},
	}})(h)
	return &world1440{c: c, model: model, console: h, db: db}
}

func (w *world1440) post(t *testing.T, who, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if who != "" {
		req.AddCookie(&http.Cookie{Name: "vornik_session", Value: who})
		req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken(who))
	}
	rec := httptest.NewRecorder()
	w.console.ServeHTTP(rec, req)
	return rec
}

// chat1440 opens the failed task's repair chat as who; the model answers with
// action. It returns the session id and the page the person sees.
func (w *world1440) chat(t *testing.T, who string, action fixitdoctor.ProposedAction) (string, string) {
	t.Helper()
	env, err := json.Marshal(fixitdoctor.FixItEnvelope{Message: "Try this.", Actions: []fixitdoctor.ProposedAction{action}})
	require.NoError(t, err)
	w.model.content = string(env)
	rec := w.post(t, who, "/ui/fixit/failed_task/"+task1440+"/message", url.Values{"project": {"proj-a"}, "message": {"set the timeout for me"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var id string
	require.NoError(t, w.db.QueryRow(`SELECT id FROM fixit_sessions ORDER BY created_at DESC, id DESC LIMIT 1`).Scan(&id), rec.Body.String())
	return id, rec.Body.String()
}

func (w *world1440) apply(t *testing.T, who, session, secret string) string {
	t.Helper()
	rec := w.post(t, who, "/ui/fixit/failed_task/"+task1440+"/actions/0/apply", url.Values{"session_id": {session}, "secret_value": {secret}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func (w *world1440) configText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(w.c.ConfigPath)
	require.NoError(t, err)
	return string(b)
}

var setTimeout1440 = fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindConfigApply, Label: "Raise the chat timeout",
	Params: map[string]string{"key": "chat.timeout", "value": "45s"}}

func (w *world1440) proposals(t *testing.T) []*persistence.ControlPlaneProposal {
	t.Helper()
	ps, err := w.c.repos.Proposals.List(context.Background(), persistence.ProposalListFilter{})
	require.NoError(t, err)
	return ps
}

// Since #1632 the click files a draft, for an administrator only, and changes
// nothing for anybody.
func TestFixIt1440_OnlyAnAdministratorProposesAConfigurationChange(t *testing.T) {
	for _, tc := range []struct {
		who   string
		files bool
	}{{"member", false}, {"owner", false}, {"admin", true}} {
		t.Run(tc.who, func(t *testing.T) {
			w := newWorld1440(t, true)
			session, _ := w.chat(t, tc.who, setTimeout1440)
			body := w.apply(t, tc.who, session, "")
			require.Equal(t, config1440, w.configText(t))
			if tc.files {
				require.Len(t, w.proposals(t), 1)
				return
			}
			require.Empty(t, w.proposals(t), "a refused action filed a proposal")
			require.Contains(t, body, "Only an administrator can do this.")
		})
	}
}

func TestFixIt1440_WithoutSignInItWorksAsBefore(t *testing.T) {
	w := newWorld1440(t, false)
	session, page := w.chat(t, "", setTimeout1440)
	require.Contains(t, page, "/actions/0/apply")
	w.apply(t, "", session, "")
	require.Len(t, w.proposals(t), 1)
}

// A change that a chat applied before #1632 keeps its rollback, and only an
// administrator has it: the check is on the caller now, not on who applied it.
func TestFixIt1440_ARollbackNeedsAnAdministratorToo(t *testing.T) {
	ctx := context.Background()
	w := newWorld1440(t, true)
	session, _ := w.chat(t, "admin", setTimeout1440)
	w.apply(t, "admin", session, "")
	id := w.proposals(t)[0].ID
	require.NoError(t, w.c.repos.Proposals.SetStatus(ctx, id, persistence.ProposalStatusApproved, "console:admin"))
	require.NoError(t, w.c.newProposalApplier().Apply(ctx, id, "console:admin", true))
	require.Contains(t, w.configText(t), "45s")
	_, err := w.db.Exec(`UPDATE fixit_sessions SET operator_id = 'console:member', applied_actions = ? WHERE id = ?`,
		`[{"kind":"config_apply","result":"applied","rollback_id":"`+id+`"}]`, session)
	require.NoError(t, err)
	rollback := url.Values{"session_id": {session}, "proposal_id": {id}}
	rec := w.post(t, "member", "/ui/fixit/failed_task/"+task1440+"/actions/rollback", rollback)
	require.Contains(t, w.configText(t), "45s", "a member rolled the daemon's configuration back")
	require.Contains(t, rec.Body.String(), "Only an administrator can do this.")
	// Nor does the chat offer it.
	req := httptest.NewRequest(http.MethodGet, "/ui/fixit/failed_task/"+task1440+"?project=proj-a&session="+session, nil)
	req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "member"})
	req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("member"))
	page := httptest.NewRecorder()
	w.console.ServeHTTP(page, req)
	require.Contains(t, page.Body.String(), "Raise the chat timeout")
	require.NotContains(t, page.Body.String(), "/actions/rollback")

	_, err = w.db.Exec(`UPDATE fixit_sessions SET operator_id = 'console:admin' WHERE id = ?`, session)
	require.NoError(t, err)
	w.post(t, "admin", "/ui/fixit/failed_task/"+task1440+"/actions/rollback", rollback)
	require.NotContains(t, w.configText(t), "45s")
}

func TestFixIt1440_OnlyAnAdministratorTurnsAFeatureOn(t *testing.T) {
	w := newWorld1440(t, true)
	session, _ := w.chat(t, "member", fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindConfigApplyGate, Label: "Turn on learning",
		Params: map[string]string{"key": "instinct.enabled"}})
	body := w.apply(t, "member", session, "")
	require.Equal(t, config1440, w.configText(t))
	require.Contains(t, body, "Only an administrator can do this.")
}

// The value is one for the installation (#626): what a member of proj-a enters
// is what proj-b's tools use.
func TestFixIt1440_AMemberDoesNotReplaceASecretOtherProjectsUse(t *testing.T) {
	action := fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindSetSecret, Label: "Enter the token", Params: map[string]string{"key": sharedName1440}}
	for _, tc := range []struct{ who, want string }{{"member", "good"}, {"owner", "new"}, {"admin", "new"}} {
		t.Run(tc.who, func(t *testing.T) {
			w := newWorld1440(t, true)
			require.NoError(t, w.c.newOperatorCredentials().Put(context.Background(), sharedName1440, []byte("good"), persistence.AdminAuditEntry{Principal: "admin"}))
			session, page := w.chat(t, tc.who, action)
			body := w.apply(t, tc.who, session, "new")
			got, _ := w.c.secretSource().Get(sharedName1440)
			require.Equal(t, tc.want, got, "the value proj-b resolves")
			require.Equal(t, tc.want == "new", strings.Contains(page, `name="secret_value"`), "the field for the value")
			require.NotContains(t, body, ">new<")
		})
	}
}

// What the chat proposes stays readable for a member, without a button, so they
// can pass it on; the project's own repairs keep theirs.
func TestFixIt1440_TheCardSaysWhoCan(t *testing.T) {
	w := newWorld1440(t, true)
	_, page := w.chat(t, "member", setTimeout1440)
	for _, want := range []string{"Raise the chat timeout", "chat.timeout", "45s", "Only an administrator can do this."} {
		require.Contains(t, page, want)
	}
	require.NotContains(t, page, "/actions/0/apply")

	session, page := w.chat(t, "member", fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindRetryTask, Label: "Run it again", Params: map[string]string{"task_id": task1440}})
	require.Contains(t, page, "/actions/0/apply")
	w.apply(t, "member", session, "")
	got, err := w.c.repos.Tasks.Get(context.Background(), task1440)
	require.NoError(t, err)
	require.Equal(t, persistence.TaskStatusQueued, got.Status, "a member retries their own project's task")
}

// Telegram belongs to the installation. From a project's chat it was checked
// with the installation's token, and the answer names the bot.
func TestFixIt1440_AProjectsChatDoesNotCheckTheInstallationsIntegrations(t *testing.T) {
	w := newWorld1440(t, true)
	session, _ := w.chat(t, "member", fixitdoctor.ProposedAction{Kind: fixitdoctor.ActionKindReprobeIntegration, Label: "Check Telegram", Params: map[string]string{"integration_id": "telegram"}})
	body := w.apply(t, "member", session, "")
	require.Contains(t, body, "belongs to the whole installation")
	if _, _, ok := w.c.uiServer.Load().LatestIntegrationProbe("telegram", "proj-a"); ok {
		t.Error("the installation's Telegram was checked from a project's chat")
	}
}

// Every browser session had the one name "local:dev", so a chat belonged to
// everybody signed in and no ledger row named the person.
func TestFixIt1440_AChatBelongsToThePersonWhoOpenedIt(t *testing.T) {
	w := newWorld1440(t, true)
	session, _ := w.chat(t, "admin", setTimeout1440)
	for _, path := range []string{"/message", "/actions/0/apply"} {
		rec := w.post(t, "member", "/ui/fixit/failed_task/"+task1440+path, url.Values{"session_id": {session}, "message": {"and now?"}})
		require.Equal(t, http.StatusNotFound, rec.Code, path)
	}
	require.Equal(t, config1440, w.configText(t))
}
