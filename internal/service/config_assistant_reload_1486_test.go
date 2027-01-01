package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/configassist"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1486: the configuration assistant read config_assistant from the
// configuration of the start. A reload that set the kill switch
// (config_assistant.paused) reported success and paused nothing, and
// `doctor feature enable config-assistant` reported "enabled and verified"
// while every request was still refused. These tests boot a real container on
// a real config.yaml, edit the file, reload, and ask over HTTP, as an operator
// would.
type assist1486 struct {
	t     *testing.T
	c     *Container
	path  string
	base  string
	calls atomic.Int32
}

func newAssist1486(t *testing.T, assistant string) *assist1486 {
	t.Helper()
	a := &assist1486{t: t, path: isolatedConfigPath(t)}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"glm-5","choices":[{"index":0,"message":{"role":"assistant","content":"Nothing to change."},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(model.Close)
	dir := filepath.Join(filepath.Dir(a.path), "configs")
	for rel, body := range map[string]string{
		"workflows/w1.md":     "---\nworkflowId: \"w1\"\ndisplayName: \"W\"\nentrypoint: \"go\"\nsteps:\n  go:\n    type: \"agent\"\n    role: \"coder\"\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n\n## Prompts\n\n### go\n\nDo the thing.\n",
		"swarms/s1.md":        "---\nswarmId: \"s1\"\ndisplayName: \"S\"\nroles:\n  - name: \"coder\"\n    runtime:\n      image: \"test:latest\"\n---\n",
		"projects/p1486.yaml": "projectId: \"p1486\"\ndisplayName: \"P\"\nswarmId: \"s1\"\ndefaultWorkflowId: \"w1\"\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600))
	}
	a.base = "api:\n  auth_enabled: false\ndatabase:\n  driver: sqlite\n  path: \":memory:\"\nstorage:\n  artifacts_path: " + t.TempDir() +
		"\nchat:\n  enabled: true\n  provider: http\n  endpoint: " + model.URL + "/v1\n  api_key: test-key\n  model: glm-5\n" +
		"a2a:\n  peers:\n    architect:\n      url: https://architect.example/a2a\n      api_key: k\n"
	a.write(assistant)
	cfg, err := config.LoadFromPath(a.path)
	require.NoError(t, err)
	c, err := newUnitTestContainer(t, cfg, a.path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.StopConfigWriterLease(context.Background()) })
	require.NotNil(t, c.apiServer.ConfigAssistant(), "the assistant is not wired; the test proves nothing")
	a.c = c
	return a
}

func (a *assist1486) write(assistant string) {
	a.t.Helper()
	require.NoError(a.t, os.WriteFile(a.path, []byte(a.base+"config_assistant:\n  judge_model: nvidia.nemotron-nano-9b-v2\n"+assistant), 0o600))
}

func (a *assist1486) reload(assistant string) {
	a.t.Helper()
	a.write(assistant)
	require.NoError(a.t, a.c.ConfigReloader.Reload())
}

func (a *assist1486) post(path, body string) string {
	a.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr, req.Host = "127.0.0.1:40000", "127.0.0.1:8080"
	rec := httptest.NewRecorder()
	a.c.HTTPServer.Handler.ServeHTTP(rec, req)
	require.Equal(a.t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

// ask sends one request and returns the refusal's code and whether a model
// was called.
func (a *assist1486) ask() (code string, modelCalled bool) {
	a.t.Helper()
	before := a.calls.Load()
	var out struct {
		Refusal *configassist.Refusal `json:"refusal"`
	}
	require.NoError(a.t, json.Unmarshal([]byte(a.post("/api/v1/operator/assist", `{"projectId":"p1486","intent":"slow it down"}`)), &out))
	if out.Refusal != nil {
		code = out.Refusal.Code
	}
	return code, a.calls.Load() > before
}

func TestConfigAssistant1486_TheKillSwitchAppliesOnAReload(t *testing.T) {
	a := newAssist1486(t, "  enabled: true\n")
	code, called := a.ask()
	require.NotEqual(t, configassist.RefusePaused, code)
	require.True(t, called, "the control: an enabled assistant calls the model")

	a.reload("  enabled: true\n  paused: true\n")
	code, called = a.ask()
	require.Equal(t, configassist.RefusePaused, code, "paused by a reload")
	require.False(t, called, "a paused assistant called a model")

	a.reload("  enabled: true\n")
	_, called = a.ask()
	require.True(t, called, "resumed by a reload")

	a.reload("  enabled: false\n")
	code, called = a.ask()
	require.Equal(t, configassist.RefusePaused, code, "closed by a reload")
	require.False(t, called)
}

// The agents' door opens and closes on a reload: the tool is offered only
// while the setting is on.
func TestConfigAssistant1486_TheAgentDoorFollowsAReload(t *testing.T) {
	a := newAssist1486(t, "  enabled: true\n")
	require.NotNil(t, a.c.composedMCP)
	offered := func() bool {
		for _, tool := range a.c.composedMCP.Tools("p1486") {
			if tool.Function.Name == "mcp__vornik__propose_config" {
				return true
			}
		}
		return false
	}
	propose := func() string {
		out, err := a.c.composedMCP.Execute(context.Background(), "p1486", "mcp__vornik__propose_config", `{"intent":"slow it down"}`)
		require.NoError(t, err)
		return out
	}
	require.False(t, offered())
	a.reload("  enabled: true\n  agent_entrypoint: true\n")
	require.True(t, offered(), "opened by a reload")
	before := a.calls.Load()
	propose()
	require.Greater(t, a.calls.Load(), before, "the control: an open door reaches the model")
	a.reload("  enabled: true\n")
	require.False(t, offered(), "closed by a reload")
	before = a.calls.Load()
	require.Contains(t, propose(), "config_assistant.agent_entrypoint", "a call that was already on its way")
	require.Equal(t, before, a.calls.Load())
}

// What the command line prints comes from these two answers.
func TestConfigAssistant1486_TheFeatureDoctorTellsTheTruth(t *testing.T) {
	a := newAssist1486(t, "  enabled: false\n")
	code, _ := a.ask()
	require.Equal(t, configassist.RefusePaused, code)
	require.Contains(t, a.post("/api/v1/doctor/features/config-assistant/enable", `{"apply":true}`), `"ok":true`)
	_, called := a.ask()
	require.True(t, called, "reported as enabled, but it still refuses")
	require.Contains(t, a.post("/api/v1/doctor/features/config-assistant/enable", `{}`), `"changes":null`, "a second plan still wants to turn it on")

	a.reload("  enabled: true\n  consult:\n    enabled: false\n    peer: architect\n")
	require.Contains(t, a.post("/api/v1/doctor/features/architect-consult/enable", `{"apply":true}`), `"ok":true`)
	require.True(t, a.c.liveConfig().ConfigAssistant.Consult.Enabled)
}

// The public page promises a record of turning the consultation on and off and
// of a change of destination. Nothing wrote one.
func TestConfigAssistant1486_TheConsultationSwitchIsRecorded(t *testing.T) {
	const on, off = "  enabled: true\n  consult:\n    enabled: true\n    peer: architect\n", "  enabled: true\n"
	a := newAssist1486(t, on)
	rows := func() (out []string) {
		list, err := a.c.repos.AdminAudit.List(context.Background(), persistence.AdminAuditFilter{TargetPrefix: "config_assistant.consult", PageSize: 50})
		require.NoError(t, err)
		for i := len(list) - 1; i >= 0; i-- {
			out = append(out, list[i].Action)
		}
		return out
	}
	require.Equal(t, []string{configassist.ConsultActionEnabled}, rows(), "on at the start")
	a.reload(on)
	require.Len(t, rows(), 1, "a reload that changes nothing adds nothing")
	a.reload(off)
	require.Equal(t, []string{configassist.ConsultActionEnabled, configassist.ConsultActionDisabled}, rows())
}
