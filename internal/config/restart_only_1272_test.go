package config

import (
	"reflect"
	"strings"
	"testing"
)

// GitHub #1272: the chat router and the vector length are read once at start,
// and a reload that changed them said nothing. No key is ever printed.
func TestRestartOnly1272_EveryChatRouterSettingIsListed(t *testing.T) {
	snap := RestartOnlySnapshotOf(&Config{})
	examined := 0
	WalkKeys(reflect.ValueOf(ChatRouterConfig{}), false, func(key string, _ reflect.StructField, _ reflect.Value) {
		examined++
		if _, ok := snap["chat.router."+key]; !ok {
			t.Errorf("chat.router.%s is not listed", key)
		}
	})
	if examined < 40 {
		t.Fatalf("saw only %d router settings", examined)
	}

	was, now := &Config{}, &Config{}
	now.Memory.EmbeddingDimension = 2560
	now.Chat.Router.Default = "http"
	now.Chat.Router.HTTP.APIKey = "planted-key"
	now.Chat.Router.HTTP.Endpoint = "http://user:planted-pass@models.example/v1"
	now.Chat.Router.OpenRouter.Referer = "https://user:planted-pass@site.example"
	now.Chat.Router.ModelFallbacks = map[string]string{"a": "b"}
	warning := RestartOnlyWarning(DiffRestartOnly(RestartOnlySnapshotOf(was), RestartOnlySnapshotOf(now)))
	for _, want := range []string{"6 settings", "memory.embedding_dimension = 2560", "chat.router.default = http",
		"chat.router.http.api_key = set (running: unset)", "http://models.example/v1", "chat.router.model_fallbacks = a: b", chatRouterReason} {
		if !strings.Contains(warning, want) {
			t.Errorf("the warning lacks %q:\n%s", want, warning)
		}
	}
	if strings.Contains(warning, "planted") {
		t.Errorf("the warning prints a secret:\n%s", warning)
	}
}
