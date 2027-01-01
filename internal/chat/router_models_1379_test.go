package chat

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1379 (missions design 10.31): a page that offers models reads the
// router's kept catalogue, so opening it does not ask every provider again.
func TestListedModels1379_ReadsTheKeptCatalogue(t *testing.T) {
	g := newRig1228(t)
	want := []string{"glm-5.3", "mimo-v2.6-flash", "qwen4", "shared-x", "zai.glm-5"}
	wrapped := &servingWrap{inner: g.r, pins: g.ocPins}
	assert.Equal(t, want, ListedModels(context.Background(), wrapped), "each model once, also behind a decorator")
	assert.Equal(t, want, ListedModels(context.Background(), wrapped))
	assert.Equal(t, int32(1), g.oc.lists.Load())

	// An old catalogue is answered at once, whatever the providers do.
	g.r.catalogue.expire()
	block := make(chan struct{})
	g.oc.blockCh = block
	assert.Equal(t, want, ListedModels(context.Background(), wrapped))
	close(block)
	require.Eventually(t, func() bool {
		g.r.catalogue.mu.Lock()
		defer g.r.catalogue.mu.Unlock()
		return g.r.catalogue.refreshing == nil
	}, 5*time.Second, time.Millisecond)
}

func TestListedModels1379_WithoutARouterOrAnAnswer(t *testing.T) {
	alone := &listedSub{overridableNamedStub: overridableNamedStub{namedStubProvider{name: "solo"}}, models: models("b", "a")}
	assert.Equal(t, []string{"a", "b"}, ListedModels(context.Background(), alone))
	alone.fail.Store(true)
	assert.Empty(t, ListedModels(context.Background(), alone))
	assert.Empty(t, ListedModels(context.Background(), nil))

	// A first listing that hangs: the caller's own limit ends the wait.
	g := newRig1228(t)
	block := make(chan struct{})
	g.oc.blockCh = block
	defer close(block)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, ListedModels(ctx, g.r))
}
