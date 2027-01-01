package api

import (
	"context"
	"testing"
)

func Test1650AgentLLMAPIKeyProbeStatuses(t *testing.T) {
	cases := []struct {
		code   int
		wantOK bool
	}{
		{200, true}, {404, false}, {500, false}, {401, false}, {403, false},
	}
	for _, c := range cases {
		h := &DoctorHandlers{chatEndpoint: "http://example.invalid/v1", chatAPIKey: "sk-test",
			probeFunc: func(context.Context, string, string) (int, error) { return c.code, nil }}
		got := h.checkAgentLLMAPIKey(context.Background())
		if c.wantOK && got.Status != "OK" {
			t.Errorf("probe %d -> OK, got %q (%s)", c.code, got.Status, got.Message)
		}
		if !c.wantOK && got.Status == "OK" {
			t.Errorf("probe %d -> not OK, got %+v", c.code, got)
		}
	}
}
