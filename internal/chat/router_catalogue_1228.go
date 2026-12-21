package chat

import (
	"context"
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
// catalogue is refreshed by one caller while the others wait, at most
// catalogueRefreshLimit; a failed or timed-out refresh keeps the previous
// catalogue and is not retried for catalogueRetryAfter.
func (r *Router) listedBy(ctx context.Context, model string) []string {
	c := r.catalogue
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Sub(c.at) >= catalogueTTL && now.Sub(c.failedAt) >= catalogueRetryAfter {
		res, ok := r.refreshCatalogue(ctx)
		if ok {
			c.update(res)
		}
		if !ok || len(res.Errors) > 0 {
			c.failedAt = time.Now() // retried no sooner than catalogueRetryAfter
		}
	}
	return c.byModel[model]
}

// refreshCatalogue runs the fan-out in a goroutine and stops waiting at the
// limit, whatever the upstream does, so the mutex is never held longer.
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
