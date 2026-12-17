package registry

// GitHub #1114 part 3 / #522 (push design, amendment 2026-12-15, change 1):
// a schedule may name a push target. The loader refuses every rule that
// needs no project (scheme, localhost, loopback, link-local, metadata, an
// empty url) and, for an agent workflow, a token_from outside its namespace.

import (
	"strings"
	"testing"
)

const schedNotifyBase1114 = "  cron: \"0 8 * * *\"\n  inputs: { since: \"2026-01-01T00:00:00Z\" }\n"

func TestBrokerValidate1114_ScheduleNotify(t *testing.T) {
	for name, y := range map[string]string{
		"public https, token":   "  notify: { url: \"https://ha.example.org/api/webhook/x\", token_from: \"secret://hermes/HA_PUSH\" }\n",
		"private lan, no token": "  notify: { url: \"http://192.168.10.5:8123/api/webhook/x\" }\n",
	} {
		b := brokerWithSchedule(t, schedNotifyBase1114+y)
		if err := b.Validate(); err != nil {
			t.Fatalf("%s: refused: %v", name, err)
		}
		if b.Schedule.Notify == nil || b.Schedule.Notify.URL == "" {
			t.Fatalf("%s: notify not parsed: %+v", name, b.Schedule)
		}
	}
	for name, c := range map[string]struct{ yaml, says string }{
		"no url":     {"  notify: { token_from: \"secret://hermes/HA_PUSH\" }\n", "notify.url"},
		"ftp":        {"  notify: { url: \"ftp://ha.example.org/x\" }\n", "notify.url"},
		"localhost":  {"  notify: { url: \"http://localhost:8123/x\" }\n", "notify.url"},
		"loopback":   {"  notify: { url: \"http://127.0.0.1:8123/x\" }\n", "notify.url"},
		"link-local": {"  notify: { url: \"http://169.254.10.1/x\" }\n", "notify.url"},
		"literal":    {"  notify: { url: \"https://ha.example.org/x\", token_from: \"abc123\" }\n", "token_from"},
	} {
		err := brokerWithSchedule(t, schedNotifyBase1114+c.yaml).Validate()
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want a refusal naming %q", name, err, c.says)
		}
	}
}

func TestAgentWorkflow1114_ScheduleNotifyTokenStaysInTheNamespace(t *testing.T) {
	own := brokerWithSchedule(t, schedNotifyBase1114+"  notify: { url: \"https://ha.example.org/x\", token_from: \"secret://hermes/HA_PUSH\" }\n")
	if err := checkAgentWorkflow("hermes--fin--digest", &Workflow{ID: "hermes--fin--digest", Broker: own}); err != nil {
		t.Fatalf("own namespace refused: %v", err)
	}
	other := brokerWithSchedule(t, schedNotifyBase1114+"  notify: { url: \"https://ha.example.org/x\", token_from: \"secret://beta/HA_PUSH\" }\n")
	if err := checkAgentWorkflow("hermes--fin--digest", &Workflow{ID: "hermes--fin--digest", Broker: other}); err == nil || !strings.Contains(err.Error(), "token_from") {
		t.Fatalf("another namespace's secret: %v", err)
	}
}
