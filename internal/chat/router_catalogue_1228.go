package chat

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// Serving a listed model from the provider that lists it (GitHub #1228;
// Ollama compatibility layer design, amendment 2026-12-21). The client chat
// endpoints use ForModel; agents, the dispatcher and the doctor keep
// providerFor.

// Catalogue timing. Variables so a test can shorten the refresh limit.
var (
	catalogueTTL          = 5 * time.Minute
	catalogueRetryAfter   = 30 * time.Second
	catalogueRefreshLimit = 5 * time.Second
)

// modelCatalogue is the router's one synchronised field: which sub-providers
// list each model, from the last aggregate. Every route, provider and option
// of the router stays immutable.
type modelCatalogue struct {
	mu         sync.Mutex
	byProvider map[string][]string // the models each sub-provider listed
	byModel    map[string][]string // the sub-providers listing each model
	at         time.Time
	failedAt   time.Time
	refreshing chan struct{} // closed when the refresh in flight ends; nil when none
}

// update takes a new aggregate. A sub-provider whose listing failed keeps
// the models it listed last time, so one provider's outage does not drop
// its models from the catalogue.
func (c *modelCatalogue) update(res ListModelsResult) {
	byProvider := map[string][]string{}
	for name, ms := range res.Providers {
		ids := make([]string, len(ms))
		for i, m := range ms {
			ids[i] = m.ID
		}
		byProvider[name] = ids
	}
	for name := range res.Errors {
		if prev, ok := c.byProvider[name]; ok {
			byProvider[name] = prev
		}
	}
	byModel := map[string][]string{}
	for name, ids := range byProvider {
		for _, id := range ids {
			byModel[id] = append(byModel[id], name)
		}
	}
	c.byProvider, c.byModel, c.at = byProvider, byModel, time.Now()
}

// expire marks the catalogue stale (tests).
func (c *modelCatalogue) expire() {
	c.mu.Lock()
	c.at = time.Time{}
	c.failedAt = time.Time{}
	c.mu.Unlock()
}

// WithRouterServing registers serving instances for enabled kinds that have
// no route: wrapped like a route's provider (reasoning defaults, the health
// gate on the router's one breaker registry), so a pinned call passes what a
// routed call passes.
func WithRouterServing(m map[string]Provider) RouterOption {
	return func(r *Router) { r.serving = m }
}

// StoreCatalogue records an aggregate a list request already made.
func (r *Router) StoreCatalogue(res ListModelsResult) {
	if len(res.Providers) == 0 {
		return
	}
	r.catalogue.mu.Lock()
	r.catalogue.update(res)
	r.catalogue.mu.Unlock()
}

// listedBy returns the sub-providers whose catalogue lists model. A stale
// catalogue is refreshed once, outside the mutex. A model the stale
// catalogue lists is answered from it at once; any other waits for the
// refresh, at most catalogueRefreshLimit, since it may be new. A failed or
// timed-out refresh keeps the previous catalogue and is not retried for
// catalogueRetryAfter.
func (r *Router) listedBy(ctx context.Context, model string) []string {
	c := r.catalogue
	c.mu.Lock()
	wait := r.refreshIfStale(ctx)
	known := c.byModel[model]
	c.mu.Unlock()
	if len(known) > 0 || wait == nil {
		return known
	}
	select {
	case <-wait:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byModel[model]
}

// refreshIfStale starts the refresh of a stale catalogue and returns the
// channel that closes when the refresh in flight ends, nil when none runs. The
// caller holds the catalogue's mutex.
func (r *Router) refreshIfStale(ctx context.Context) <-chan struct{} {
	c := r.catalogue
	now := time.Now()
	if c.refreshing == nil && now.Sub(c.at) >= catalogueTTL && now.Sub(c.failedAt) >= catalogueRetryAfter {
		done := make(chan struct{})
		c.refreshing = done
		go func() {
			res, ok := r.refreshCatalogue(context.WithoutCancel(ctx)) // it serves every waiter
			c.mu.Lock()
			if ok {
				c.update(res)
			}
			if !ok || len(res.Errors) > 0 {
				c.failedAt = time.Now() // retried no sooner than catalogueRetryAfter
			}
			c.refreshing = nil
			c.mu.Unlock()
			close(done)
		}()
	}
	return c.refreshing
}

// ListedModels names every model the provider can list, sorted, for a form that
// offers them (GitHub #1379). A router answers from its catalogue, also from a
// stale one, and waits for the first listing until ctx ends. Nothing when
// nobody answers.
func ListedModels(ctx context.Context, p Provider) []string {
	r, ok := FindInChain[*Router](p)
	if !ok {
		res, _ := AggregateModels(ctx, p)
		var ids []string
		for _, ms := range res.Providers {
			for _, m := range ms {
				ids = append(ids, m.ID)
			}
		}
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	c := r.catalogue
	c.mu.Lock()
	defer c.mu.Unlock()
	if wait := r.refreshIfStale(ctx); wait != nil && len(c.byModel) == 0 {
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		c.mu.Lock()
	}
	return slices.Sorted(maps.Keys(c.byModel))
}

// refreshCatalogue runs the fan-out in a goroutine and stops waiting at the
// limit, whatever the upstream does. The caller holds no lock.
func (r *Router) refreshCatalogue(ctx context.Context) (ListModelsResult, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogueRefreshLimit)
	defer cancel()
	done := make(chan ListModelsResult, 1)
	go func() { done <- r.ListModels(ctx) }()
	select {
	case res := <-done:
		return res, len(res.Providers) > 0 || len(res.Errors) > 0
	case <-ctx.Done():
		return ListModelsResult{}, false
	}
}

// servingFor returns the wrapped instance a call to kind name goes through:
// the first route of that kind, else the fallback when it is that kind, else
// the registered serving instance.
func (r *Router) servingFor(name string) (Provider, bool) {
	for _, route := range r.routes {
		if route.Name == name && route.Provider != nil {
			return route.Provider, true
		}
	}
	if name == r.fallbackName && r.fallback != nil {
		return r.fallback, true
	}
	p, ok := r.serving[name]
	return p, ok && p != nil
}

// WithServingModel pins kind name's serving instance to model.
func (r *Router) WithServingModel(name, model string) (Provider, bool) {
	p, ok := r.servingFor(name)
	if !ok {
		return nil, false
	}
	o, ok := p.(ModelOverridable)
	if !ok {
		return nil, false
	}
	return o.WithModel(model), true
}

// ForModel is the client chat endpoints' model pin. An explicit route wins
// as in WithModel; a model no route claims and exactly one sub-provider lists
// goes to that sub-provider's serving instance; anything else takes today's
// path. Agents never come here.
func ForModel(ctx context.Context, p Provider, model string) Provider {
	o, overridable := p.(ModelOverridable)
	if !overridable {
		return p
	}
	if model == "" {
		return p
	}
	r, ok := FindInChain[*Router](p)
	if !ok {
		return o.WithModel(model)
	}
	if _, matched := r.Resolves(model); matched {
		return o.WithModel(model)
	}
	if names := r.listedBy(ctx, model); len(names) == 1 {
		if pinned, ok := r.WithServingModel(names[0], model); ok {
			r.logger.Debug().Str("model", model).Str("provider", names[0]).Msg("router: served by listing (unrouted)")
			return pinned
		}
	}
	return o.WithModel(model)
}
