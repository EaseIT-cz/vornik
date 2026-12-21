package service

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1228: only enabled kinds that neither a route nor router.default
// serves get a serving instance; a routed kind is pinned through its route.
func TestServingInstancesForUnroutedKinds_1228(t *testing.T) {
	stub := func() chat.Provider { return chat.NewFreeOnlyProvider(nil) } // any non-nil provider
	bedrock, oc, httpP := stub(), stub(), stub()
	subs := map[string]chat.Provider{"bedrock": bedrock, "ollama_cloud": oc, "http": httpP}
	routes := []chat.Route{{Prefix: "glm-", Name: "ollama_cloud", Provider: oc}}
	got := servingInstancesForUnroutedKinds(subs, routes, "bedrock")
	assert.Len(t, got, 1)
	assert.Contains(t, got, "http")
}

// GitHub #1228: a client_list_providers name that is not an enabled
// sub-provider stops the chat router at load, naming the enabled ones.
func TestCheckClientListProviders_1228(t *testing.T) {
	subs := map[string]chat.Provider{"ollama_cloud": chat.NewFreeOnlyProvider(nil), "http": chat.NewFreeOnlyProvider(nil)}
	assert.NoError(t, checkClientListProviders([]string{"ollama_cloud", "http"}, subs))
	assert.NoError(t, checkClientListProviders(nil, subs))
	err := checkClientListProviders([]string{"vertex"}, subs)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), `"vertex" is not an enabled sub-provider (enabled: http, ollama_cloud)`)
	}
}
