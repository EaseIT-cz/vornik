package service

// GitHub #1383: a tool returned a password for the person, and the person got
// no copy of it in Telegram. The incident was a published page's password, but
// nothing here is about that service: any mapped tool goes the same way.
//
// Two things stood in the way. The configured prefix ended in "_" and matched
// no tool, so nothing was captured (production: task_credentials empty, 135
// tool answers with a password). And a chat in the default "short" verbosity
// was not sent the captured credential at all.
//
// Found at: production. This is the highest level the repository reaches: the
// configuration text, the real Execute loop over SQLite, a real result.json,
// the sealed store, and the request that reaches the Telegram API.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/slack"
)

// service1383 is one mapped tool and what it answered.
type service1383 struct {
	mapping, tool, output string
	label, value, link    string
}

// textService1383 answers in prose; the mapping is the one from the incident.
func textService1383(tool, password string) service1383 {
	const link = "https://pages.test/p/k3J9-xQ"
	return service1383{tool: tool, label: "viewing password", value: password, link: link,
		output: "Published.\nView: " + link + "\nExpires: 2027-01-31\nPassword: " + password + " — share this separately",
		mapping: `
  - tool: "mcp__pages__pages_"
    credential_pattern: 'Password:\s*(\S+)'
    artifact_pattern: 'View:\s*(\S+)'
    label: "viewing password"
`}
}

// jsonService1383 is an invented service that answers in JSON. Its code has
// characters that JSON and Telegram's markup escape.
func jsonService1383(t *testing.T) service1383 {
	s := service1383{tool: "mcp__roomkeys__issue_access", label: "access code", value: "Q\"7<x>&z-41`k", link: "https://rooms.test/r/12",
		mapping: `
  - tool: "mcp__roomkeys__"
    credential_field: "data.entry.code"
    artifact_field: "data.room_url"
    label: "access code"
`}
	b, err := json.Marshal(map[string]any{"data": map[string]any{"entry": map[string]any{"code": s.value}, "room_url": s.link}})
	require.NoError(t, err)
	s.output = string(b)
	return s
}

func (s service1383) result(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"status": "COMPLETED", "outcome": "closure_request",
		"closure_request": map[string]any{"summary": "It is done."},
		"toolAudit":       []map[string]any{{"audit_id": "a1", "tool": s.tool, "input": `{"title":"Plan"}`, "output": s.output}},
	})
	require.NoError(t, err)
	return string(b)
}

func start1383(t *testing.T, s service1383, chatID ...string) *daemon1250 {
	t.Helper()
	from := "telegram:777"
	if len(chatID) > 0 {
		from = chatID[0]
	}
	d := start1250(t, from, func(c *Container) []executor.Option {
		c.ConfigPath = filepath.Join(t.TempDir(), "config.yaml")
		c.repos.AgentSecrets = countSecrets571{}
		require.NoError(t, yaml.Unmarshal([]byte("enabled: true\ntool_credentials:"+s.mapping), &c.Config.Secrets))
		detector, actions, err := buildSecretsDetector(c.Config.Secrets)
		require.NoError(t, err)
		audit := auditredact.New(c.repos.ToolAudit, detector, actions, nil, c.Config.Secrets.TrustedOutputTools, &c.Logger)
		return []executor.Option{executor.WithSecrets(detector, actions), executor.WithToolAuditRepository(audit),
			executor.WithToolCredentials(c.toolCredentialMappings(), c.sealedTaskCredentials())}
	})
	d.rt.result = s.result(t)
	return d
}

// request1383 is the one Telegram request to the chat that holds text.
func request1383(t *testing.T, d *daemon1250, chatID int64, text string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, raw := range d.w.at("telegram request") {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &m))
		if int64(m["chat_id"].(float64)) == chatID && strings.Contains(m["text"].(string), text) {
			found = append(found, m)
		}
	}
	require.Len(t, found, 1, "requests to %d with %q: %v", chatID, text, d.w.at("telegram request"))
	return found[0]
}

// code1383 reads what the request's entities mark as code, in UTF-16 units as
// Telegram does.
func code1383(m map[string]any) []string {
	units := utf16.Encode([]rune(m["text"].(string)))
	var out []string
	entities, _ := m["entities"].([]any)
	for _, raw := range entities {
		if e := raw.(map[string]any); e["type"] == "code" {
			from := int(e["offset"].(float64))
			out = append(out, string(utf16.Decode(units[from:from+int(e["length"].(float64))])))
		}
	}
	return out
}

// The incident: a published page, answered in prose.
func TestIssuedPassword_1383_ReachesTelegramAsCode(t *testing.T) {
	checkIssuedCredential1383(t, textService1383("mcp__pages__pages_publish_page", "vK7-qp2Xw_9Lm"))
}

// Another service, answered in JSON, with its own label.
func TestIssuedCredential_1383_AJSONServiceReachesTelegramAsCode(t *testing.T) {
	checkIssuedCredential1383(t, jsonService1383(t))
}

func checkIssuedCredential1383(t *testing.T, s service1383) {
	t.Helper()
	d := start1383(t, s)
	password := s.value
	ctx := context.Background()
	require.NoError(t, d.watchers.Watch(ctx, "t1", -555))

	d.run(persistence.TaskStatusCompleted)

	// The person's private chat, in the default verbosity.
	m := request1383(t, d, 777, s.label)
	require.Contains(t, m["text"], s.label+": "+password+"\n")
	require.Equal(t, []string{password}, code1383(m), "one tap copies the password, and only it")
	require.Contains(t, m["text"], "\n  "+s.link, "the link stays outside the code, so it can be opened")

	// A group learns that there is one, and not what it is (#518).
	require.NotContains(t, request1383(t, d, -555, "sent to private chats only")["text"], password)
	for _, raw := range d.w.at("telegram request") {
		if !strings.Contains(raw, `"chat_id":777`) {
			for _, form := range executor.CarriedCredentialForms(password) {
				require.NotContains(t, raw, form)
			}
		}
	}

	// At rest: the audit holds the marker, and the store a sealed value (#578).
	project := "p1"
	rows, err := d.c.repos.ToolAudit.List(ctx, persistence.ToolAuditFilter{ProjectID: &project})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Contains(t, rows[0].ToolOutput, executor.CarriedCredentialMarker)
	for _, form := range executor.CarriedCredentialForms(password) {
		require.NotContains(t, rows[0].ToolOutput, form)
	}
	stored, err := d.c.repos.TaskCredentials.ListByTaskLatestExecution(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.NotContains(t, stored[0].Value, password)
}

// A look-alike tool is not the configured one: its password is not carried.
func TestIssuedPassword_1383_ALookAlikeToolIsNotCaptured(t *testing.T) {
	d := start1383(t, textService1383("mcp__pages__pagesque_publish_page", "vK7-qp2Xw_9Lm"))
	d.run(persistence.TaskStatusCompleted)
	stored, err := d.c.repos.TaskCredentials.ListByTaskLatestExecution(context.Background(), "t1")
	require.NoError(t, err)
	require.Empty(t, stored)
	for _, raw := range d.w.at("telegram request") {
		require.NotContains(t, raw, "vK7-qp2Xw_9Lm")
	}
}

// Slack: a direct message carries the value, a channel only says that there is
// one (#518).
func TestIssuedCredential_1383_SlackTellsOnlyADirectMessage(t *testing.T) {
	s := jsonService1383(t)
	for _, tc := range []struct {
		name, chatID string
		private      bool
	}{
		{"direct message", "slack:T1/D1#1700000000.000100", true},
		{"channel", "slack:T1/C1#1700000000.000100", false},
		{"group message", "slack:T1/G1#1700000000.000100", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := start1383(t, s, tc.chatID)
			d.run(persistence.TaskStatusCompleted)
			sent := d.w.at("slack")
			require.Len(t, sent, 1)
			var m struct{ Text string }
			require.NoError(t, json.Unmarshal([]byte(sent[0]), &m))
			require.Contains(t, m.Text, "Finished")
			if tc.private {
				// The value holds a backtick, so Slack needs a block; it reads
				// the escaped characters back as they were.
				require.Contains(t, m.Text, "access code: ```\n"+strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s.value)+"\n```")
				require.Contains(t, m.Text, "\n  "+s.link)
				return
			}
			require.Contains(t, m.Text, "not shown in a channel")
			require.NotContains(t, m.Text, s.link)
			for _, form := range executor.CarriedCredentialForms(s.value) {
				require.NotContains(t, sent[0], form)
			}
		})
	}
}

// GitHub #1406: a person who lost access while the task ran still got the
// notice with the password. Access is checked again when it is sent.
func TestIssuedCredential_1406_SlackChecksThePersonAgain(t *testing.T) {
	const dm, channel = "slack:T1/D1#1700000000.000100", "slack:T1/C1#1700000000.000100"
	linked := func(p *authz.Principal) *chatauth.Shim {
		return chatauth.New(resolver480{principals: map[string]*authz.Principal{"slack:U1": p}}, nil, zerolog.Nop())
	}
	for _, tc := range []struct {
		name, chatID string
		senders      []string
		shim         *chatauth.Shim
		value, told  bool
	}{
		// The task is p1's. An app's list is worth the app's one project (#1417).
		{"on the list of another project's app", "p2 " + dm, []string{"U1"}, nil, false, false},
		{"still on the list", dm, []string{"U1"}, nil, true, true},
		{"taken off the list", dm, []string{"U2"}, nil, false, false},
		{"a linked member of the project", dm, []string{"U2"}, linked(&authz.Principal{UserID: "u1", Role: authz.RoleUser, Projects: []string{"p1"}}), true, true},
		{"a linked account of another project", dm, []string{"U2"}, linked(&authz.Principal{UserID: "u1", Role: authz.RoleUser, Projects: []string{"p2"}}), false, false},
		{"a linked account without access", dm, []string{"U2"}, linked(&authz.Principal{UserID: "u1", Role: authz.RoleUser}), false, false},
		{"a channel has no one person", channel, []string{"U2"}, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := jsonService1383(t)
			chatID, otherApp := strings.CutPrefix(tc.chatID, "p2 ")
			d := start1383(t, s, chatID)
			if otherApp {
				d.c.SlackChannels[0] = slackApp1250(t, d.w, "p2")
			}
			ch := d.c.SlackChannels[0]
			_, err := ch.SetInstallationAllowlists("T1", slack.InstallationConfig{TeamID: "T1", SenderAllowlist: tc.senders})
			require.NoError(t, err)
			if tc.shim != nil {
				ch.SetIdentityShim(tc.shim)
			}

			d.run(persistence.TaskStatusCompleted)

			sent := strings.Join(d.w.at("slack"), "\n")
			require.Equal(t, tc.told, strings.Contains(sent, "Finished"), sent)
			require.Equal(t, tc.value, strings.Contains(sent, s.link), sent)
		})
	}
}
