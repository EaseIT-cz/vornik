package chat

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1228 (Ollama compatibility layer design, amendment 2026-12-21;
// found at production: Home Assistant picked models Vornik listed and every
// one failed on the default provider). A client call for a model no route
// claims is served by the one sub-provider whose catalogue lists it, through
// that kind's serving (wrapped) instance.

// listedSub is a bare sub-provider: it lists models and pins one.
type listedSub struct {
	overridableNamedStub
	models  []ModelInfo
	lists   atomic.Int32
	fail    atomic.Bool
	blockCh chan struct{} // when set, ListModels waits on it and ignores ctx
}

func (l *listedSub) ListModels(_ context.Context) ([]ModelInfo, error) {
	l.lists.Add(1)
	if l.blockCh != nil {
		<-l.blockCh
	}
	if l.fail.Load() {
		return nil, errors.New("upstream down")
	}
	return l.models, nil
}

// servingWrap stands for the queue, reasoning and health wrappers: it counts
// the pins that pass through it.
type servingWrap struct {
	namedStubProvider
	inner Provider
	pins  *atomic.Int32
}

func (w *servingWrap) WithModel(m string) Provider {
	w.pins.Add(1)
	return w.inner.(ModelOverridable).WithModel(m)
}
func (w *servingWrap) Unwrap() Provider { return w.inner }

func models(ids ...string) []ModelInfo {
	out := make([]ModelInfo, len(ids))
	for i, id := range ids {
		out[i] = ModelInfo{ID: id}
	}
	return out
}

type rig1228 struct {
	r                  *Router
	bedrock, oc, httpS *listedSub
	ocPins, httpPins   *atomic.Int32
}

// newRig1228: bedrock is the fallback; ollama_cloud has a route (glm-);
// http has no route and is served through WithRouterServing.
func newRig1228(t *testing.T) *rig1228 {
	t.Helper()
	g := &rig1228{
		bedrock:  &listedSub{overridableNamedStub: overridableNamedStub{namedStubProvider{name: "bedrock"}}, models: models("zai.glm-5", "shared-x")},
		oc:       &listedSub{overridableNamedStub: overridableNamedStub{namedStubProvider{name: "ollama_cloud"}}, models: models("glm-5.3", "mimo-v2.6-flash", "shared-x")},
		httpS:    &listedSub{overridableNamedStub: overridableNamedStub{namedStubProvider{name: "http"}}, models: models("qwen4")},
		ocPins:   &atomic.Int32{},
		httpPins: &atomic.Int32{},
	}
	ocServing := &servingWrap{inner: g.oc, pins: g.ocPins}
	r, err := NewRouter(g.bedrock, []Route{{Prefix: "glm-", Provider: ocServing, Name: "ollama_cloud"}},
		WithRouterFallbackName("bedrock"),
		WithRouterSubs(map[string]Provider{"bedrock": g.bedrock, "ollama_cloud": g.oc, "http": g.httpS}),
		WithRouterServing(map[string]Provider{"http": &servingWrap{inner: g.httpS, pins: g.httpPins}}),
	)
	require.NoError(t, err)
	g.r = r
	return g
}

func pinnedModel(p Provider) string { return p.Model() }

func TestForModel1228_AnExplicitRouteStillWins(t *testing.T) {
	g := newRig1228(t)
	p := ForModel(context.Background(), g.r, "glm-5.3")
	assert.Equal(t, "glm-5.3", pinnedModel(p))
	assert.Equal(t, int32(1), g.ocPins.Load(), "the route's wrapped provider was not used")
	assert.Equal(t, int32(0), g.oc.lists.Load(), "a routed model read the catalogue")
}

func TestForModel1228_AListedUnroutedModelGoesToItsListingProvider(t *testing.T) {
	g := newRig1228(t)
	p := ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	assert.Equal(t, "mimo-v2.6-flash", pinnedModel(p))
	assert.Equal(t, int32(1), g.ocPins.Load(), "not pinned through ollama_cloud's serving instance")

	// A kind with no route: the container-built serving instance.
	p = ForModel(context.Background(), g.r, "qwen4")
	assert.Equal(t, "qwen4", pinnedModel(p))
	assert.Equal(t, int32(1), g.httpPins.Load(), "not pinned through http's serving instance")
}

func TestForModel1228_TwoListersOrNoneKeepTodaysPath(t *testing.T) {
	g := newRig1228(t)
	for _, m := range []string{"shared-x", "nowhere-1"} {
		p := ForModel(context.Background(), g.r, m)
		assert.Equal(t, m, pinnedModel(p), "the fallback passes the model through")
		assert.Equal(t, int32(0), g.ocPins.Load()+g.httpPins.Load(), "%s left today's path", m)
	}
}

func TestForModel1228_NoRouterInTheChain(t *testing.T) {
	plain := &overridableNamedStub{namedStubProvider{name: "solo"}}
	assert.Equal(t, "m", pinnedModel(ForModel(context.Background(), plain, "m")))
}

func TestForModel1228_TwoRoutesOfOneKindUseTheFirst(t *testing.T) {
	oc := &listedSub{overridableNamedStub: overridableNamedStub{namedStubProvider{name: "ollama_cloud"}}, models: models("mimo-1")}
	first, second := &atomic.Int32{}, &atomic.Int32{}
	r, err := NewRouter(&overridableNamedStub{namedStubProvider{name: "bedrock"}}, []Route{
		{Prefix: "glm-", Provider: &servingWrap{inner: oc, pins: first}, Name: "ollama_cloud"},
		{Prefix: "kimi-", Provider: &servingWrap{inner: oc, pins: second}, Name: "ollama_cloud"},
	}, WithRouterFallbackName("bedrock"), WithRouterSubs(map[string]Provider{"ollama_cloud": oc}))
	require.NoError(t, err)
	ForModel(context.Background(), r, "mimo-1")
	assert.Equal(t, int32(1), first.Load())
	assert.Equal(t, int32(0), second.Load())
}

func TestForModel1228_TheCatalogueIsReadOnceAndKeptOnFailure(t *testing.T) {
	g := newRig1228(t)
	ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	ForModel(context.Background(), g.r, "qwen4")
	assert.Equal(t, int32(1), g.oc.lists.Load(), "the catalogue was read twice within its lifetime")

	// Expire it; the refresh fails: the previous catalogue still serves, and
	// the failure is not retried at once.
	g.r.catalogue.expire()
	g.oc.fail.Store(true)
	p := ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	assert.Equal(t, "mimo-v2.6-flash", pinnedModel(p))
	require.Eventually(t, func() bool { // the refresh runs beside the answer (#1231)
		g.r.catalogue.mu.Lock()
		defer g.r.catalogue.mu.Unlock()
		return !g.r.catalogue.failedAt.IsZero()
	}, time.Second, time.Millisecond)
	assert.Equal(t, int32(2), g.ocPins.Load(), "a failed refresh dropped the previous catalogue")
	ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	assert.Equal(t, int32(2), g.oc.lists.Load(), "a failed refresh was retried at once")
}

func TestForModel1228_ConcurrentMissesMakeOneRefresh(t *testing.T) {
	g := newRig1228(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); ForModel(context.Background(), g.r, "mimo-v2.6-flash") }()
	}
	wg.Wait()
	assert.Equal(t, int32(1), g.oc.lists.Load())
}

func TestForModel1228_ARefreshThatHangsReleasesCallersAtTheLimit(t *testing.T) {
	prev := catalogueRefreshLimit
	catalogueRefreshLimit = 50 * time.Millisecond
	t.Cleanup(func() { catalogueRefreshLimit = prev })
	g := newRig1228(t)
	g.oc.blockCh = make(chan struct{}) // ignores cancellation
	t.Cleanup(func() { close(g.oc.blockCh) })
	start := time.Now()
	p := ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	assert.Less(t, time.Since(start), time.Second, "a hung upstream stalled the call past the limit")
	assert.Equal(t, "mimo-v2.6-flash", pinnedModel(p), "today's path, the model passed through")
	assert.Equal(t, int32(0), g.ocPins.Load())
}

// GitHub #1231 item 3 (found at review): the refresh held the mutex, so one
// slow upstream stalled every call, also those the stale catalogue answers.
func TestForModel1231_AStaleCatalogueAnswersWhileTheRefreshRuns(t *testing.T) {
	g := newRig1228(t)
	ForModel(context.Background(), g.r, "mimo-v2.6-flash") // fills the catalogue
	g.r.catalogue.expire()
	g.oc.blockCh = make(chan struct{})
	t.Cleanup(func() { close(g.oc.blockCh) })
	start := time.Now()
	for range 3 {
		ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	}
	assert.Less(t, time.Since(start), catalogueRefreshLimit/2, "a known model waited for the refresh")
	assert.Equal(t, int32(4), g.ocPins.Load(), "a known model left its provider")
	require.Eventually(t, func() bool { return g.oc.lists.Load() == 2 }, time.Second, time.Millisecond, "one refresh, not one per call")
}

func TestForModel1228_AListRequestStoresTheCatalogue(t *testing.T) {
	g := newRig1228(t)
	g.r.StoreCatalogue(g.r.ListModels(context.Background()))
	reads := g.oc.lists.Load()
	ForModel(context.Background(), g.r, "mimo-v2.6-flash")
	assert.Equal(t, reads, g.oc.lists.Load(), "a stored catalogue was read again")
}
