package cli

import (
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
)

// Art 15(1)(c): every named endpoint is a recipient of prompt content, each
// with its own host, location and config key (GitHub #819).
func TestSubjectRecipients_NamedEndpoints819(t *testing.T) {
	cfg := &config.Config{}
	cfg.Chat.Enabled, cfg.Chat.Provider = true, "router"
	cfg.Chat.Router.Endpoints = map[string]config.ChatEndpointConfig{
		"hosted":  {Endpoint: "https://api.example.com/v1"},
		"gpu-box": {Endpoint: "http://10.1.2.3:8080/v1"},
	}
	got := subjectRecipients(cfg)
	want := []struct{ name, key, dest, loc string }{
		{"http:gpu-box", "chat.router.endpoints.gpu-box", "10.1.2.3", datasubject.LocationLocal},
		{"http:hosted", "chat.router.endpoints.hosted", "api.example.com", datasubject.LocationRemote},
	}
	if len(got) != len(want) {
		t.Fatalf("recipients = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		if g := got[i]; g.Name != w.name || g.ConfigKey != w.key || g.Destination != w.dest || g.Location != w.loc {
			t.Errorf("recipient %d = %+v, want %+v", i, g, w)
		}
	}
}
