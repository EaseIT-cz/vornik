package api

// GitHub #1114 part 3 / #522 (push design, amendment 2026-12-15, change 3):
// a scheduled run of a workflow whose schedule names a push target gets
// that target registered, with the token resolved from the namespace's
// secret at fire. A token the project was not granted, or that is unset,
// registers the target without a bearer; a daemon that does not push, or a
// URL the project may not reach, registers nothing. The run is never
// failed by any of these.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/mcpauth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type memPushConfigs1114 struct {
	mu   sync.Mutex
	rows map[string]persistence.A2APushConfig
}

func (m *memPushConfigs1114) Set(_ context.Context, c persistence.A2APushConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]persistence.A2APushConfig{}
	}
	m.rows[c.TaskID] = c
	return nil
}
func (m *memPushConfigs1114) Get(_ context.Context, id string) (*persistence.A2APushConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.rows[id]; ok {
		return &c, nil
	}
	return nil, persistence.ErrNotFound
}

type mapSecrets1114 map[string]string

func (m mapSecrets1114) Get(name string) (string, bool) { v, ok := m[name]; return v, ok }

// scheduledNotifyRegistry is seedScheduledRegistry's tree with a notify on
// the schedule and, when granted, the token's secret in the project's
// permissions.secrets.
func scheduledNotifyRegistry(t *testing.T, url string, granted bool) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"projects", "swarms", "workflows"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
	}
	write := func(rel, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644))
	}
	perms := ""
	if granted {
		perms = "permissions:\n  secrets: [hermes/HA_PUSH]\n"
	}
	write("swarms/hermes--fin.md", "---\nswarmId: hermes--fin\nroles:\n  - name: reader\n    runtime:\n      image: test-image\n    permissions:\n      allowedTools: [file_write]\n---\n")
	write("projects/hermes--fin.yaml", "projectId: hermes--fin\ndisplayName: Fin\nswarmId: hermes--fin\ndefaultWorkflowId: hermes--fin--digest\ndefaultPriority: 50\nbroker: true\ncompanion_push:\n  allowed_cidrs: [192.168.10.0/24]\n"+perms)
	write("projects/hermes--home.yaml", "projectId: hermes--home\ndisplayName: Home\nswarmId: hermes--fin\ndefaultWorkflowId: hermes--fin--digest\ndefaultPriority: 50\nbroker: true\n")
	md := strings.Replace(scheduledWorkflowMD, `"inputs":{"month":"%s"}}`,
		`"inputs":{"month":"previous"},"notify":{"url":"`+url+`","token_from":"secret://hermes/HA_PUSH"}}`, 1)
	write("workflows/hermes--fin--digest.md", md)
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	require.NotNil(t, reg.GetWorkflow("hermes--fin--digest"), "the scheduled workflow did not load")
	return reg
}

func fireNotify1114(t *testing.T, reg *registry.Registry, push *memPushConfigs1114, secrets mapSecrets1114) *persistence.A2APushConfig {
	t.Helper()
	srv, keys, _ := newScheduleServer(t, reg)
	if push != nil {
		srv.companionPushConfigs = push
	}
	srv.scheduleSecrets = func() mcpauth.SecretSource { return secrets }
	require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{ID: "akey-h", ProjectID: "hermes--home", Name: "hermes",
		KeyHash: "h", KeyPrefix: "sk-vornik-hermes", ClientKind: "hermes", CreatedAt: time.Now(), AgentAdmin: true, AgentNamespace: "hermes"}))
	id, err := srv.FireScheduledBroker(context.Background(), "hermes--fin--digest", "sched:hermes--fin--digest:2026-12-16T08:00")
	require.NoError(t, err, "the run is never failed by its push target")
	require.NotEmpty(t, id)
	if push == nil {
		return nil
	}
	c, err := push.Get(context.Background(), id)
	if err != nil {
		return nil
	}
	return c
}

func TestFireScheduledBroker1114_RegistersTheSchedulesPushTarget(t *testing.T) {
	push := &memPushConfigs1114{}
	c := fireNotify1114(t, scheduledNotifyRegistry(t, "http://192.168.10.5:8123/api/webhook/abc", true), push, mapSecrets1114{"hermes/HA_PUSH": "tok-123"})
	require.NotNil(t, c)
	require.Equal(t, "http://192.168.10.5:8123/api/webhook/abc", c.URL)
	require.Equal(t, "tok-123", c.Token)
}

func TestFireScheduledBroker1114_NoBearerWhenUnsetOrNotGranted(t *testing.T) {
	push := &memPushConfigs1114{}
	c := fireNotify1114(t, scheduledNotifyRegistry(t, "https://ha.example.org/x", true), push, mapSecrets1114{})
	require.NotNil(t, c, "an unset secret still registers the target")
	require.Empty(t, c.Token)

	push = &memPushConfigs1114{}
	c = fireNotify1114(t, scheduledNotifyRegistry(t, "https://ha.example.org/x", false), push, mapSecrets1114{"hermes/HA_PUSH": "tok-123"})
	require.NotNil(t, c, "a reference outside permissions.secrets registers the target without its token")
	require.Empty(t, c.Token)
}

func TestFireScheduledBroker1114_NothingWhenThePushCannotGo(t *testing.T) {
	// The daemon does not push.
	c := fireNotify1114(t, scheduledNotifyRegistry(t, "https://ha.example.org/x", true), nil, mapSecrets1114{"hermes/HA_PUSH": "tok"})
	require.Nil(t, c)
	// A private address the project no longer allows (the list changed after approval).
	push := &memPushConfigs1114{}
	c = fireNotify1114(t, scheduledNotifyRegistry(t, "http://10.1.2.3/x", true), push, mapSecrets1114{"hermes/HA_PUSH": "tok"})
	require.Nil(t, c)
}

func TestFireScheduledBroker1114_NoNotifyRegistersNothing(t *testing.T) {
	push := &memPushConfigs1114{}
	srv, keys, _ := newScheduleServer(t, seedScheduledRegistry(t, "previous"))
	srv.companionPushConfigs = push
	require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{ID: "akey-h", ProjectID: "hermes--home", Name: "hermes",
		KeyHash: "h", KeyPrefix: "sk-vornik-hermes", ClientKind: "hermes", CreatedAt: time.Now(), AgentAdmin: true, AgentNamespace: "hermes"}))
	_, err := srv.FireScheduledBroker(context.Background(), "hermes--fin--digest", "sched:x")
	require.NoError(t, err)
	require.Empty(t, push.rows)
}

// Review a8c3 F8: the fire path logs a class and the reference, never the
// token's value, whatever happens to it (registered, invalid).
func TestFireScheduledBroker1114_NeverLogsTheTokenValue(t *testing.T) {
	for name, secret := range map[string]string{"valid": "tok-SECRETVALUE", "invalid": "tok SECRETVALUE with spaces"} {
		var buf bytes.Buffer
		reg := scheduledNotifyRegistry(t, "https://ha.example.org/x", true)
		srv, keys, _ := newScheduleServer(t, reg)
		srv.logger = zerolog.New(&buf)
		srv.companionPushConfigs = &memPushConfigs1114{}
		srv.scheduleSecrets = func() mcpauth.SecretSource { return mapSecrets1114{"hermes/HA_PUSH": secret} }
		require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{ID: "akey-h", ProjectID: "hermes--home", Name: "hermes",
			KeyHash: "h", KeyPrefix: "sk-vornik-hermes", ClientKind: "hermes", CreatedAt: time.Now(), AgentAdmin: true, AgentNamespace: "hermes"}))
		_, err := srv.FireScheduledBroker(context.Background(), "hermes--fin--digest", "sched:"+name)
		require.NoError(t, err)
		require.NotContains(t, buf.String(), "SECRETVALUE", "%s: the token's value reached the log", name)
		if name == "invalid" {
			require.Contains(t, buf.String(), `"class":"invalid"`)
			require.Contains(t, buf.String(), "secret://hermes/HA_PUSH")
		}
	}
}

// GitHub #1150 B1-F3 (found at review, the 2026.12.4 audit): every refusal
// branch logged the notify URL, so a secret in its query or path reached the
// daemon log. It logs the host only.
func TestFireScheduledBroker1150_RefusalLogsTheHostOnly(t *testing.T) {
	var buf bytes.Buffer
	reg := scheduledNotifyRegistry(t, "http://10.1.2.3/hook/PATHSECRET?token=QUERYSECRET", true)
	srv, keys, _ := newScheduleServer(t, reg)
	srv.logger = zerolog.New(&buf)
	srv.companionPushConfigs = &memPushConfigs1114{}
	srv.scheduleSecrets = func() mcpauth.SecretSource { return mapSecrets1114{} }
	require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{ID: "akey-h", ProjectID: "hermes--home", Name: "hermes",
		KeyHash: "h", KeyPrefix: "sk-vornik-hermes", ClientKind: "hermes", CreatedAt: time.Now(), AgentAdmin: true, AgentNamespace: "hermes"}))
	_, err := srv.FireScheduledBroker(context.Background(), "hermes--fin--digest", "sched:refused")
	require.NoError(t, err)
	require.Contains(t, buf.String(), "url_refused", "the refusal is logged")
	require.Contains(t, buf.String(), "10.1.2.3", "the host is named")
	require.NotContains(t, buf.String(), "QUERYSECRET")
	require.NotContains(t, buf.String(), "PATHSECRET")
}

// GitHub #1705: a schedule approved before 2027.1.0 may send its credential
// over http. The run still pushes, without the bearer; only an address of the
// operator's own network (the case above) keeps it.
func TestFireScheduledBroker1705_NoBearerOverHTTP(t *testing.T) {
	push := &memPushConfigs1114{}
	c := fireNotify1114(t, scheduledNotifyRegistry(t, "http://ha.example.org/x", true), push, mapSecrets1114{"hermes/HA_PUSH": "tok-123"})
	require.NotNil(t, c)
	require.Empty(t, c.Token)
}
