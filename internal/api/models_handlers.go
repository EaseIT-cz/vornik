package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/pricing"
)

// openAIModelEntry is the canonical OpenAI /v1/models row shape.
// Third-party SDKs (openai-python, openai-node, LangChain, the
// Vercel AI SDK, …) all parse this exact envelope; if we return
// our internal modelEntry / modelsResponse the SDK's schema
// validator rejects the response before any downstream call
// runs. Operator-observed 2026-05-16: OpenAI SDK clients
// surfaced this as a 500 on their side, masquerading as a
// daemon-side error.
type openAIModelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"` // always "model"
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// openAIModelsResponse is the wire shape openai-python checks
// for: {object:"list", data:[{...}]}. The data is sorted to
// match the canonical /api/v1/models flat list so clients
// paginate predictably even though we don't yet honour a real
// cursor.
type openAIModelsResponse struct {
	Object string             `json:"object"` // always "list"
	Data   []openAIModelEntry `json:"data"`
}

// modelEntry is the per-model record returned by GET /api/v1/models.
// It extends chat.ModelInfo with the pricing crosswalk so operators
// can see, in one place, which models a provider serves AND whether
// they have a cost entry that the executor can use to compute spend.
type modelEntry struct {
	// embedded discovery fields
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Source   string `json:"source"`
	OwnedBy  string `json:"owned_by,omitempty"`
	Created  int64  `json:"created,omitempty"`
	// pricing crosswalk; Priced is false when the model isn't in
	// pricing.yaml — those models will accrue cost at the configured
	// `default` rate (or zero) until an entry is added.
	Priced              bool    `json:"priced"`
	InputUSDPerMillion  float64 `json:"input_usd_per_m,omitempty"`
	OutputUSDPerMillion float64 `json:"output_usd_per_m,omitempty"`
	ReasoningMultiplier float64 `json:"reasoning_multiplier,omitempty"`
}

// modelsResponse is the top-level shape for GET /api/v1/models.
// Models is the flat aggregated list (all sub-providers concatenated,
// sorted by provider then ID) so a CLI can render a single table
// without re-stitching. Errors mirrors chat.ListModelsResult.Errors —
// keys are sub-provider names whose ListModels failed; the rest of
// the response is unaffected. The error texts and PricingPath are for an
// operator only (GitHub #1740).
type modelsResponse struct {
	Models      []modelEntry      `json:"models"`
	Errors      map[string]string `json:"errors,omitempty"`
	PricingPath string            `json:"pricing_path,omitempty"`
}

// ListModels handles GET /api/v1/models. It walks every chat
// sub-provider that implements ModelLister, aggregates their lists
// (via the router), and crosswalks against pricing.yaml when
// configured. Returns 503 CHAT_NOT_CONFIGURED when no chat provider
// is wired, mirroring the chat-completions proxy's behaviour.
func (s *Server) ListModels(w http.ResponseWriter, r *http.Request) {
	s.listModels(w, r, false)
}

// ListClientModels serves GET /v1/models, the OpenAI-compatible list clients
// read: ListModels narrowed to chat.router.client_list_providers (GitHub
// #1228). /api/v1/models, which the console reads, stays complete.
func (s *Server) ListClientModels(w http.ResponseWriter, r *http.Request) {
	s.listModels(w, r, true)
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request, narrow bool) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.chatProvider == nil {
		respondError(w, http.StatusServiceUnavailable, "CHAT_NOT_CONFIGURED",
			"chat provider not configured; model discovery requires chat.provider to be enabled")
		return
	}

	// The aggregating ListModels lives on *chat.Router. When the
	// dispatcher is configured with a single sub-provider directly
	// (provider != "router"), the chatProvider may itself implement
	// ModelLister — fall through to that path.
	// The aggregating ListModels lives on *chat.Router. The container
	// often wraps it with QueuedProvider for concurrency bounding, so
	// we ask both shapes in order:
	//   1. *chat.Router directly (no wrapping)
	//   2. *chat.QueuedProvider via its ListModelsAggregated, which
	//      unwraps to the inner *Router when present
	//   3. Any chat.ModelLister (single-provider deployments — only
	//      one sub-provider, no router involved)
	// chat.AggregateModels walks the provider's decorator chain, so a
	// capability held by an inner provider is not hidden by its wrappers.
	// This used to assert on s.chatProvider directly, which meant the
	// FallbackProvider layer added when chat.router.model_fallbacks is
	// configured (2026-07-18) severed discovery: the endpoint answered 200
	// with an empty list and no errors, indistinguishable from "no models".
	// The bool is what restores that distinction.
	result, answered := chat.AggregateModels(r.Context(), s.chatProvider)
	if !answered {
		respondError(w, http.StatusNotImplemented, "DISCOVERY_UNSUPPORTED",
			"the configured chat provider does not implement model discovery")
		return
	}

	// Pricing crosswalk. A missing or unparseable pricing.yaml is a
	// soft failure — log and proceed with Priced=false everywhere so
	// the discovery surface still returns useful data.
	var table *pricing.Table
	if s.pricingPath != "" {
		t, err := pricing.Load(s.pricingPath)
		if err != nil {
			s.logger.Warn().Err(err).Str("path", s.pricingPath).Msg("models endpoint: pricing.yaml load failed")
		} else {
			table = t
		}
	}

	s.storeChatCatalogue(result) // GitHub #1228: chat calls reuse this aggregate
	flat := s.modelRows(result, table, narrow)

	// Stable sort: provider first (so the operator-facing CLI groups
	// rows naturally), model ID second.
	sort.SliceStable(flat, func(i, j int) bool {
		if flat[i].Provider != flat[j].Provider {
			return flat[i].Provider < flat[j].Provider
		}
		return flat[i].ID < flat[j].ID
	})

	w.Header().Set("Content-Type", "application/json")

	// OpenAI-canonical response shape for the /v1/models alias path
	// (registered alongside /api/v1/models in routes.go). The
	// canonical path keeps the vornik-internal {models, errors,
	// pricing_path} envelope that the CLI + dashboard consume; the
	// /v1/ path emits {object:"list", data:[...]} that openai-python
	// + the rest of the OpenAI client ecosystem expects.
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		nowUnix := time.Now().Unix()
		data := make([]openAIModelEntry, 0, len(flat))
		for _, m := range flat {
			created := m.Created
			if created == 0 {
				created = nowUnix
			}
			data = append(data, openAIModelEntry{
				ID:      m.ID,
				Object:  "model",
				Created: created,
				OwnedBy: m.OwnedBy,
			})
		}
		if err := json.NewEncoder(w).Encode(openAIModelsResponse{Object: "list", Data: data}); err != nil {
			s.logger.Warn().Err(err).Msg("models endpoint (/v1): response encode failed")
		}
		return
	}

	// GitHub #1740: a provider's error quotes its address or its reply, and the
	// price list's path is the host's. Only who may read the operator view of
	// error text gets them.
	resp := modelsResponse{Models: flat, Errors: result.Errors, PricingPath: s.pricingPath}
	if s.errorTextAccess(r) != ErrorTextOperator {
		resp.Errors, resp.PricingPath = withheldModelErrors(result.Errors), ""
	}

	if err := json.NewEncoder(w).Encode(resp); err != nil {
		s.logger.Warn().Err(err).Msg("models endpoint: response encode failed")
	}
}

// modelListFailedText is what a caller other than an operator reads for a
// provider whose list failed (GitHub #1740).
const modelListFailedText = "this provider's models could not be listed; an administrator can see why"

// withheldModelErrors keeps which providers failed and drops why.
func withheldModelErrors(errs map[string]string) map[string]string {
	out := make(map[string]string, len(errs))
	for provider := range errs {
		out[provider] = modelListFailedText
	}
	return out
}

// clientListsProvider reports whether the client model lists show provider:
// every provider when chat.router.client_list_providers is empty (GitHub
// #1228).
func (s *Server) clientListsProvider(provider string) bool {
	return len(s.clientListProviders) == 0 || slices.Contains(s.clientListProviders, provider)
}

// storeChatCatalogue hands a list request's aggregate to the chat router, so
// the client chat endpoints serve listed models without listing again.
func (s *Server) storeChatCatalogue(res chat.ListModelsResult) {
	if r, ok := chat.FindInChain[*chat.Router](s.chatProvider); ok {
		r.StoreCatalogue(res)
	}
}

// modelRows flattens an aggregate into list rows with their prices, keeping
// only the client-listed providers when narrow (GitHub #1228).
func (s *Server) modelRows(result chat.ListModelsResult, table *pricing.Table, narrow bool) []modelEntry {
	flat := make([]modelEntry, 0, 32)
	for provider, models := range result.Providers {
		if narrow && !s.clientListsProvider(provider) {
			continue
		}
		for _, m := range models {
			entry := modelEntry{
				ID:       m.ID,
				Provider: provider,
				Source:   m.Source,
				OwnedBy:  m.OwnedBy,
				Created:  m.Created,
			}
			if table != nil {
				if p, known := table.Lookup(m.ID); known {
					entry.Priced = true
					entry.InputUSDPerMillion = p.InputUSDPerMillion
					entry.OutputUSDPerMillion = p.OutputUSDPerMillion
					entry.ReasoningMultiplier = p.ReasoningMultiplier
				}
			}
			flat = append(flat, entry)
		}
	}

	return flat
}
