package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1230: the container's own wiring runs a mission: the loop starts
// with the other loops, a turn reaches the configured chat model over HTTP
// with only the tools a mission may use, its task is created by the shared
// creator, and the turn's tokens are recorded for the mission.
func TestContainerRunsAMission1230(t *testing.T) {
	var mu sync.Mutex
	var offered []string
	calls := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") || !strings.Contains(string(raw), "Water the garden") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		defer mu.Unlock()
		calls++
		message := `{"role":"assistant","content":"waiting"}`
		if calls == 1 {
			for _, tool := range req.Tools {
				offered = append(offered, tool.Function.Name)
			}
			message = `{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"create_task","arguments":"{\"type\":\"research\",\"prompt\":\"look\"}"}}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"r","model":"test-model","choices":[{"index":0,"message":`+message+`,"finish_reason":"stop"}],"usage":{"prompt_tokens":70,"completion_tokens":7,"total_tokens":77}}`)
	}))
	defer model.Close()

	cfgPath := isolatedConfigPath(t)
	for rel, body := range map[string]string{
		"workflows/w1.md":     "---\nworkflowId: \"w1\"\nentrypoint: \"go\"\nsteps:\n  go:\n    type: \"agent\"\n    role: \"coder\"\n    prompt: \"x\"\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n",
		"swarms/s1.md":        "---\nswarmId: \"s1\"\nroles:\n  - name: \"coder\"\n    runtime:\n      image: \"test:latest\"\n---\n",
		"projects/m1230.yaml": "projectId: \"m1230\"\ndisplayName: \"M\"\nswarmId: \"s1\"\ndefaultWorkflowId: \"w1\"\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(cfgPath), "configs", rel), []byte(body), 0o600))
	}
	cfg := newComposerWiringTestConfig(t)
	cfg.Node.Profile = "all"
	cfg.Chat.Endpoint, cfg.Chat.ContextSize = model.URL+"/v1", 50_000
	cfg.Missions.Enabled = true
	cfg.TaintLineage.EnforcementMode, cfg.TaintLineage.JudgeModel = "judge", "second-model"
	const adminKey = "sk-vornik-missions-page-admin"
	cfg.API.AuthEnabled, cfg.API.APIKeys = true, []string{adminKey}
	cfg.Admin.Enabled, cfg.Admin.AllowedKeys = true, []string{adminKey}
	c, err := newUnitTestContainer(t, cfg, cfgPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.StopConfigWriterLease(context.Background()) })
	require.NotNil(t, c.missions, "missions.enabled turns them on")
	m, err := c.missions.service.Start(t.Context(), missions.StartParams{ProjectID: "m1230", Charter: "Water the garden."})
	require.NoError(t, err)
	c.startMissions()
	require.Eventually(t, func() bool {
		got, err := c.repos.Missions.Get(t.Context(), m.ID)
		return err == nil && got.TurnNo == 1 && got.LeaseExpiresAt == nil
	}, 30*time.Second, 20*time.Millisecond, "the first turn must end")
	c.stopMissions(t.Context())

	tasks, err := c.repos.Tasks.List(t.Context(), persistence.TaskFilter{MissionID: &m.ID})
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "w1", *tasks[0].WorkflowID)
	used, err := c.repos.Missions.TokensToday(t.Context(), m.ID, time.Now().UTC())
	require.NoError(t, err)
	require.EqualValues(t, 154, used)
	mu.Lock()
	defer mu.Unlock()
	for _, tool := range []string{"create_task", "cancel_task", "mission_wait", "mission_ask", "list_tasks"} {
		require.Contains(t, offered, tool)
	}
	// GitHub #1295: the container gives its console the same missions.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/missions", nil)
	req.Header.Set("X-API-Key", adminKey)
	c.HTTPServer.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Water the garden.")
	// Its page shows the daemon's decider for a project that sets none.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/missions/m1230/"+m.ID, nil)
	req.Header.Set("X-API-Key", adminKey)
	c.HTTPServer.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `value="judge" selected`)
	require.Contains(t, rec.Body.String(), `value="second-model"`)
	for _, tool := range []string{"web_submit", "send_email", "retry_task", "remember", "switch_project", "compose_automation"} {
		require.NotContains(t, offered, tool)
	}
}

// Missions are off by default: nothing is built, so no loop can start.
func TestMissionsAreOffByDefault1230(t *testing.T) {
	cfg := newComposerWiringTestConfig(t)
	cfg.Node.Profile = "all"
	cfg.Chat.Endpoint = "http://127.0.0.1:1/v1"
	c, err := newUnitTestContainer(t, cfg, isolatedConfigPath(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.StopConfigWriterLease(context.Background()) })
	_, err = c.buildMissions()
	require.NoError(t, err, "only the switch keeps them off")
	require.Nil(t, c.missions)
}

// A mission's model must be one the daemon has in its price table or in
// runtime.agent_llm.model_limits, and its context size comes from there.
func TestMissionModel1230(t *testing.T) {
	c := &Container{Config: &config.Config{}}
	c.Config.Chat.Model, c.Config.Chat.ContextSize = "chat-model", 1000
	c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{"local-model": {ContextSize: 32_000}}
	require.True(t, c.missionModelKnown("local-model"))
	require.False(t, c.missionModelKnown("other"))
	require.Equal(t, 32_000, c.missionModelWindow("local-model"))
	require.Equal(t, 1000, c.missionModelWindow(""))
	require.Zero(t, c.missionModelWindow("other"))
}

// The operator declares an MCP tool a read with broker_read_only and the
// server's allowed_tools, both together, in the mission's own project.
func TestOperatorDeclaresRead1230(t *testing.T) {
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"p": {ID: "p", MCP: registry.ProjectMCP{Servers: []registry.MCPServerConfig{
		{Name: "mail", BrokerReadOnly: true, AllowedTools: []string{"search"}},
		{Name: "open", BrokerReadOnly: true},
		{Name: "rw", AllowedTools: []string{"search"}},
	}}}})
	c := &Container{Registry: reg}
	declared := c.operatorDeclaresRead("p")
	require.True(t, declared("mail", "search"))
	for _, no := range [][2]string{{"mail", "send"}, {"open", "search"}, {"rw", "search"}, {"other", "search"}} {
		require.False(t, declared(no[0], no[1]), no)
	}
	require.False(t, c.operatorDeclaresRead("q")("mail", "search"))
}

// In an agent's project the daemon writes broker_read_only and allowed_tools
// itself, from the tools' names (review of 42d5180e5). So it is no operator's
// word: after the agent's add_mcp_server and the person's approval on the
// phone, only the server's own readOnlyHint makes a tool a read. And the chat
// loop a mission runs on offers no MCP tool of an agent's project at all
// (dispatcher/agent_fence.go), so the mission's model sees none of them.
func TestAgentProjectsMissionReadsOnlyDeclaredTools1230(t *testing.T) {
	var mu sync.Mutex
	var offered []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		for _, tool := range req.Tools {
			offered = append(offered, tool.Function.Name)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"r","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer model.Close()
	f := newAgentAdminFixtureWith(t, func(cfg *config.Config) {
		cfg.Missions.Enabled = true
		cfg.Chat.Endpoint, cfg.Chat.ContextSize = model.URL+"/v1", 50_000
	})
	// Names the name rule still takes for reads although they may write (its
	// limits since GitHub #1256); mark_as_read and the like are writes now.
	byName := []string{"search_messages", "query_table", "lock_get", "gmail_label_get"}
	tools := []fakeTool{{Name: "look", Annotations: map[string]any{"readOnlyHint": true}}}
	for _, name := range byName {
		tools = append(tools, fakeTool{Name: name})
	}
	mail := newDescribedMCP(t, "", tools...)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "comms", Purpose: "Mail"})
	f.approve(f.do(agentadmin.VerbAddMCPServer, agentadmin.AddMCPServerInput{Project: "comms", Name: "mail", URL: mail.URL,
		Auth: agentadmin.MCPAuthInput{Mode: "none"}}))
	server := f.c.Registry.GetProject("hermes--comms").MCP.Servers[0]
	require.True(t, server.BrokerReadOnly, "the daemon wrote the declaration")
	require.Subset(t, server.AllowedTools, byName)

	require.Len(t, f.c.mcpManager.Tools("hermes--comms"), len(tools), "the server is connected")
	require.NotNil(t, f.c.missions)
	reads := f.c.missions.service.ReadOnlyTool
	require.True(t, reads("hermes--comms", "mcp__mail__look"))
	for _, name := range byName {
		require.False(t, reads("hermes--comms", "mcp__mail__"+name), name)
	}
	_, err := f.c.missions.service.Start(t.Context(), missions.StartParams{ProjectID: "hermes--comms", Charter: "Read the mail."})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		f.c.missions.service.Tick(t.Context())
		mu.Lock()
		defer mu.Unlock()
		return len(offered) > 0
	}, 30*time.Second, 20*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, offered, "list_tasks")
	for _, name := range offered {
		require.False(t, strings.HasPrefix(name, "mcp__"), name)
	}
}

type executorShutdownFunc func()

func (f executorShutdownFunc) Shutdown(context.Context) error { f(); return nil }

// The missions loop has ended before the executor is paused, so a turn gives
// its mission back while everything it needs still runs.
func TestShutdownStopsMissionsFirst1230(t *testing.T) {
	t.Setenv("VORNIK_DRAIN_GRACE_SECONDS", "0")
	st := &missionsState{service: missions.New(missions.Deps{Leader: func() bool { return false }})}
	c := &Container{Logger: zerolog.Nop(), missions: st}
	c.startMissions()
	ended := false
	c.testExecShutdown = executorShutdownFunc(func() {
		select {
		case <-st.done:
			ended = true
		default:
		}
	})
	_ = c.shutdown()
	require.True(t, ended)
}

// A turn that does not let go holds the shutdown for five seconds, not for
// ever.
func TestStopMissionsIsBounded1230(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Container{Logger: zerolog.Nop(), missions: &missionsState{cancel: func() {}, done: make(chan struct{})}}
		began := time.Now()
		c.stopMissions(context.Background())
		require.Equal(t, 5*time.Second, time.Since(began))
	})
}
