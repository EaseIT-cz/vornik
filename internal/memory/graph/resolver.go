package graph

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

//go:embed resolver_prompt.txt
var resolverSystemPrompt string

// EmbedFn is the signature the resolver expects for name-vector
// generation. Production wires *memory.Embedder.Embed; tests pass
// a closure. Returning ([][]float32, nil) with len == len(texts)
// is the success contract; an empty slice means "embeddings
// disabled" and the resolver falls back to a name-equality check
// before deferring to the LLM.
// projectID is required: embedding spend is billed per project, and the
// resolver/searcher/pipeline all know their project at call time even though the
// closure is wired at daemon level. Without it, KG-side embedding spend could
// only be attributed to "infrastructure", which would be a lie about project
// work (2026-08-12-embed-spend-attribution-design.md §8.4).
type EmbedFn func(ctx context.Context, projectID string, texts []string) ([][]float32, error)

// Resolution is the resolver's verdict for a single candidate,
// returned in input order so the orchestrator can zip it back
// against the source []Candidate slice.
type Resolution struct {
	// Decision: "match" | "new" | "ambiguous". The orchestrator
	// translates "match" into an alias-add + mention-insert,
	// "new" into a fresh entity row + mention, and "ambiguous"
	// into a quarantined row that surfaces in the operator UI.
	Decision string
	// MatchID is the existing entity ID when Decision == "match".
	// Empty otherwise.
	MatchID string
	// MergeAliases is the surface forms (typically just the
	// candidate name) the orchestrator should add to the matched
	// entity's aliases JSONB array.
	MergeAliases []string
	// Reason is a one-sentence justification — stored on the
	// resulting entity_mention row for forensics and rendered in
	// the resolver-decision tile in the memory pipeline UI.
	Reason string
	// ShortCircuit is true when the resolver decided without an
	// LLM call (see tryShortCircuit). Counted in metrics so the
	// dashboard can show what percentage of resolves bypass the
	// model — that ratio is what makes the pipeline affordable
	// at scale.
	ShortCircuit bool
}

// ResolveMetrics carries token + short-circuit attribution back
// to the orchestrator so per-chunk cost dashboards stay accurate.
type ResolveMetrics struct {
	Model            string
	PromptTokens     int
	CompletionTokens int
	// Input the provider wrote to and served from its prompt cache; not part
	// of PromptTokens.
	CacheCreationTokens int
	CacheReadTokens     int
	ProviderCostUSD     *float64 // what the provider said it charged (GitHub #1240)
	Recipient           string   // who received the prompt (GitHub #819); "" on a cache hit
	// ShortCircuited is the count of candidates resolved without
	// touching the LLM. Together with len(input) this gives the
	// short-circuit ratio.
	ShortCircuited int
	// LLMResolved is the count of candidates the LLM decided.
	LLMResolved int
	// InvalidMatchIDs counts model "match" decisions whose match_id was
	// empty or named no entity of the project, downgraded to "ambiguous"
	// (LLD §3.3c, GitHub #419).
	InvalidMatchIDs int
}

// ReasonInvalidMatchID is the Resolution.Reason of a model "match" whose
// match_id names no entity of the project (LLD §3.3c, GitHub #419).
const ReasonInvalidMatchID = "resolver match_id not an entity of this project"

// Resolver implements Stage 2 of the KG pipeline: deduplication
// of extractor output against the existing knowledge_entities
// catalog. Two-tier design:
//
//  1. Embed the candidate name, pull top-K same-type catalog
//     entries by pgvector cosine distance, and take a match that
//     needs no model (tryShortCircuit). The LLD §4.2 estimates that
//     ~70% of decisions resolve here; it was never measured.
//  2. Remaining candidates batch into a single LLM call with the
//     full catalog slice attached, returning per-candidate
//     decisions in input order.
//
// The two-tier split is the cost-discipline knob — running every
// candidate through the LLM would multiply per-chunk spend ~3×
// on steady-state corpora.
type Resolver struct {
	Client      chat.Provider
	Model       string
	Entities    persistence.KnowledgeEntityRepository
	Embedder    EmbedFn
	CatalogTopK int
	// CosineGate is the minimum cosine similarity to qualify for
	// the short-circuit. 0 → 0.95 (LLD §4.2a).
	CosineGate float32
	// LevenGate is the maximum Levenshtein edit distance between
	// candidate.Name and catalog hit's canonical_name to qualify
	// for the short-circuit. 0 → 3.
	LevenGate int
	// MaxAttempts caps LLM retry on transient failures. 0 → 3.
	MaxAttempts int
}

// NewResolver constructs a Resolver with documented defaults.
func NewResolver(client chat.Provider, model string, repo persistence.KnowledgeEntityRepository, embed EmbedFn) *Resolver {
	return &Resolver{
		Client: client, Model: model, Entities: repo, Embedder: embed,
		CatalogTopK: 50, CosineGate: 0.95, LevenGate: 3, MaxAttempts: 3,
	}
}

// Resolve decides each candidate against the project's existing
// knowledge_entities catalog. Returns one Resolution per input
// candidate, in input order.
func (r *Resolver) Resolve(ctx context.Context, projectID string, cands []Candidate) ([]Resolution, *ResolveMetrics, error) {
	if r == nil || r.Entities == nil {
		return nil, nil, fmt.Errorf("Resolver.Resolve: repository not configured")
	}
	metrics := &ResolveMetrics{Model: r.Model}
	if len(cands) == 0 {
		return nil, metrics, nil
	}

	out := make([]Resolution, len(cands))
	// Track which indices need LLM resolution after the
	// short-circuit pass; entries the gate handled stay nil here.
	needsLLM := make([]int, 0, len(cands))
	// Per-candidate catalog used for the LLM prompt. Keyed by
	// index so we can build a single batched call below.
	catalogs := make(map[int][]*persistence.KnowledgeEntity, len(cands))

	for i, c := range cands {
		hits, vec, err := r.shortlist(ctx, projectID, c)
		if err != nil {
			return nil, metrics, err
		}
		if dec, ok := r.tryShortCircuit(c, vec, hits); ok {
			out[i] = dec
			metrics.ShortCircuited++
			continue
		}
		catalogs[i] = hits
		needsLLM = append(needsLLM, i)
	}

	if len(needsLLM) == 0 {
		return out, metrics, nil
	}

	llmRes, llmMetrics, err := r.runLLM(ctx, cands, needsLLM, catalogs)
	if err != nil {
		// runLLM returns populated metrics with the error when a response
		// was received but unreadable (no choices / bad JSON) — the call
		// was paid, so the caller (the NED gate) must still bill it.
		if llmMetrics != nil {
			metrics.PromptTokens += llmMetrics.PromptTokens
			metrics.CompletionTokens += llmMetrics.CompletionTokens
			metrics.CacheCreationTokens += llmMetrics.CacheCreationTokens
			metrics.CacheReadTokens += llmMetrics.CacheReadTokens
			metrics.ProviderCostUSD = llmMetrics.ProviderCostUSD
			metrics.Recipient = llmMetrics.Recipient
			metrics.Model = llmMetrics.Model
		}
		return nil, metrics, err
	}
	shown := make(map[string]struct{})
	for _, hits := range catalogs {
		for _, h := range hits {
			if h != nil && h.ID != "" {
				shown[h.ID] = struct{}{}
			}
		}
	}
	for idx, res := range llmRes {
		res.MatchID = strings.TrimSpace(res.MatchID)
		if res.Decision == "match" && !r.matchIDIsEntity(ctx, projectID, res.MatchID, shown) {
			// GitHub #419: the model's match_id was used as the entity id
			// unverified. Production read back real catalog ids with digits
			// dropped or changed; Postgres refused the mention insert (an FK
			// violation, reported as "not found") and quarantined the chunk,
			// SQLite stored links to nothing. Not repaired to the row it
			// resembles (a wrong link is worse than none) and not minted as
			// "new" (the duplicate the resolver exists to prevent): the
			// design's "cannot decide" bucket.
			res = Resolution{Decision: "ambiguous", Reason: ReasonInvalidMatchID}
			metrics.InvalidMatchIDs++
		}
		out[idx] = res
	}
	metrics.LLMResolved = len(needsLLM)
	metrics.PromptTokens += llmMetrics.PromptTokens
	metrics.CompletionTokens += llmMetrics.CompletionTokens
	metrics.CacheCreationTokens += llmMetrics.CacheCreationTokens
	metrics.CacheReadTokens += llmMetrics.CacheReadTokens
	metrics.ProviderCostUSD = llmMetrics.ProviderCostUSD
	metrics.Recipient = llmMetrics.Recipient
	if llmMetrics.Model != "" {
		metrics.Model = llmMetrics.Model
	}
	return out, metrics, nil
}

// matchIDIsEntity reports whether a model-written match_id names an entity of
// the project: a catalog row shown in this call (read from the table in this
// pass, so no query), or else a row Get returns with the same project_id. The
// fallback keeps a match to a real entity the model was not shown in this
// call. A Get error of any kind rejects the match: the chunk then completes
// with the candidate as ambiguous rather than failing on a link it cannot
// make (LLD §3.3c).
func (r *Resolver) matchIDIsEntity(ctx context.Context, projectID, id string, shown map[string]struct{}) bool {
	if id == "" {
		return false
	}
	if _, ok := shown[id]; ok {
		return true
	}
	e, err := r.Entities.Get(ctx, id)
	return err == nil && e != nil && e.ProjectID == projectID
}

// shortlist embeds the candidate name (when an embedder is wired)
// and asks the repository for the top-K same-type catalog entries
// by cosine distance. Empty embedder → fall back to a small name
// prefix lookup so the resolver still has SOMETHING to reason
// over instead of going blind. The candidate's vector is returned
// with the hits, nil when there is none.
func (r *Resolver) shortlist(ctx context.Context, projectID string, c Candidate) ([]*persistence.KnowledgeEntity, []float32, error) {
	topK := r.CatalogTopK
	if topK <= 0 {
		topK = 50
	}
	var vec []float32
	if r.Embedder != nil {
		vecs, err := r.Embedder(ctx, projectID, []string{c.Name})
		if err == nil && len(vecs) == 1 {
			vec = vecs[0]
		}
	}
	if len(vec) > 0 {
		hits, err := r.Entities.SimilarByEmbedding(ctx, projectID, c.Type, vec, topK)
		if err == nil && len(hits) > 0 {
			return hits, vec, nil
		}
	}
	// Fallback: name-substring lookup keeps the resolver
	// productive when pgvector is missing or the embedder
	// returned nothing (e.g. endpoint disabled).
	hits, err := r.Entities.List(ctx, persistence.KnowledgeEntityFilter{
		ProjectID: projectID,
		Types:     []string{c.Type},
		NameLike:  c.Name,
		Limit:     topK,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("resolver shortlist: %w", err)
	}
	return hits, vec, nil
}

// shortNameRunes is the longest name that is short: three edits change half
// of it, so only an equal name matches without the model (LLD §4.2a).
const shortNameRunes = 6

// tryShortCircuit decides a candidate without the model (LLD §4.2a). An equal
// name matches wherever it ranks. Otherwise only the nearest entry can match,
// as another spelling of the same name. Until GitHub #1466 the similarity was
// not compared, and one date or price became another name of the next.
func (r *Resolver) tryShortCircuit(c Candidate, vec []float32, hits []*persistence.KnowledgeEntity) (Resolution, bool) {
	for _, h := range hits {
		if h != nil && strings.EqualFold(c.Name, h.CanonicalName) {
			return shortCircuitMatch(c, h, "equal name"), true
		}
	}
	if len(hits) == 0 || hits[0] == nil || !r.sameSpelling(c.Name, vec, hits[0]) {
		return Resolution{}, false
	}
	return shortCircuitMatch(c, hits[0], "embedding+leven short-circuit (top catalog hit)"), true
}

// sameSpelling reports whether name is another spelling of e's name: near in
// meaning and in letters, not short, and without a digit. One edit in a digit
// is another date, amount or version, and so is one in the word beside it
// ("June 2026", "1250 EUR").
func (r *Resolver) sameSpelling(name string, vec []float32, e *persistence.KnowledgeEntity) bool {
	other := e.CanonicalName
	if strings.ContainsFunc(name+other, unicode.IsDigit) ||
		min(utf8.RuneCountInString(name), utf8.RuneCountInString(other)) <= shortNameRunes {
		return false
	}
	cosineGate, levenGate := r.CosineGate, r.LevenGate
	if cosineGate <= 0 {
		cosineGate = 0.95
	}
	if levenGate <= 0 {
		levenGate = 3
	}
	// cosineSim is 0 when either vector is missing.
	return cosineSim(vec, e.Embedding) >= cosineGate &&
		levenshtein(strings.ToLower(name), strings.ToLower(other)) <= levenGate
}

func shortCircuitMatch(c Candidate, e *persistence.KnowledgeEntity, reason string) Resolution {
	aliases := []string{}
	if c.Name != e.CanonicalName && !aliasContains(e.Aliases, c.Name) {
		aliases = append(aliases, c.Name)
	}
	return Resolution{
		Decision:     "match",
		MatchID:      e.ID,
		MergeAliases: aliases,
		Reason:       reason,
		ShortCircuit: true,
	}
}

// runLLM batches the un-resolved candidates into a single chat
// completion. The LLM sees per-candidate slots (with a stable
// candidate_id) plus the same-type catalog and emits one JSON
// decision per slot in input order.
func (r *Resolver) runLLM(ctx context.Context, all []Candidate, indices []int, catalogs map[int][]*persistence.KnowledgeEntity) (map[int]Resolution, *ResolveMetrics, error) {
	type promptCand struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Surface string `json:"surface,omitempty"`
		Subtype string `json:"subtype,omitempty"`
	}
	type promptCat struct {
		ID            string `json:"id"`
		CanonicalName string `json:"canonical_name"`
		Aliases       any    `json:"aliases,omitempty"`
		Description   string `json:"description,omitempty"`
	}

	candsPayload := make([]promptCand, 0, len(indices))
	catSet := make(map[string]promptCat) // dedup catalog rows across candidates
	for _, i := range indices {
		c := all[i]
		candsPayload = append(candsPayload, promptCand{
			ID: candidateID(i), Type: c.Type, Name: c.Name, Surface: c.Surface, Subtype: c.Subtype,
		})
		for _, h := range catalogs[i] {
			if h == nil || h.ID == "" {
				continue
			}
			if _, seen := catSet[h.ID]; seen {
				continue
			}
			var aliases any
			if len(h.Aliases) > 0 {
				_ = json.Unmarshal(h.Aliases, &aliases)
			}
			catSet[h.ID] = promptCat{
				ID: h.ID, CanonicalName: h.CanonicalName,
				Aliases: aliases, Description: h.Description,
			}
		}
	}
	cats := make([]promptCat, 0, len(catSet))
	for _, v := range catSet {
		cats = append(cats, v)
	}

	candsJSON, _ := json.Marshal(candsPayload)
	catsJSON, _ := json.Marshal(cats)
	user := "CANDIDATES:\n" + string(candsJSON) + "\n\nCATALOG:\n" + string(catsJSON)

	maxAttempts := r.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	client := pickModel(r.Client, r.Model)
	if client == nil {
		return nil, &ResolveMetrics{Model: r.Model}, fmt.Errorf("resolver: chat client not configured")
	}

	resp, err := completeWithRetry(ctx, client, []chat.Message{
		{Role: "system", Content: resolverSystemPrompt},
		{Role: "user", Content: user},
	}, maxAttempts)
	metrics := &ResolveMetrics{Model: r.Model}
	// Before the error: an answer that was cut off comes with one, and was paid.
	if resp != nil {
		metrics.PromptTokens = resp.Usage.PromptTokens
		metrics.CompletionTokens = resp.Usage.CompletionTokens
		metrics.CacheCreationTokens, metrics.CacheReadTokens = resp.Usage.CacheCreationTokens, resp.Usage.CacheReadTokens
		metrics.ProviderCostUSD = resp.Usage.ProviderCostUSD
		metrics.Recipient = resp.Recipient
		if resp.Model != "" {
			metrics.Model = resp.Model
		}
	}
	if err != nil {
		return nil, metrics, fmt.Errorf("resolver LLM call failed: %w", err)
	}
	if len(resp.Choices) == 0 {
		return nil, metrics, fmt.Errorf("resolver returned no choices")
	}
	raw := stripJSONFence(resp.Choices[0].Message.Content)
	parsed, err := parseResolverOutput(raw)
	if err != nil {
		return nil, metrics, fmt.Errorf("resolver JSON parse: %w", err)
	}
	// Map decisions back to original indices via candidate_id.
	indexByID := make(map[string]int, len(indices))
	for _, i := range indices {
		indexByID[candidateID(i)] = i
	}
	out := make(map[int]Resolution, len(parsed))
	for _, d := range parsed {
		idx, ok := indexByID[d.CandidateID]
		if !ok {
			continue
		}
		out[idx] = Resolution{
			Decision:     normalizeDecision(d.Decision),
			MatchID:      d.MatchID,
			MergeAliases: d.MergeAliases,
			Reason:       d.Reason,
		}
	}
	// Any candidate the model dropped on the floor falls through
	// as "ambiguous" — better to flag than silently lose evidence.
	for _, i := range indices {
		if _, ok := out[i]; !ok {
			out[i] = Resolution{Decision: "ambiguous", Reason: "resolver omitted decision for this candidate"}
		}
	}
	return out, metrics, nil
}

type resolverDecision struct {
	CandidateID  string   `json:"candidate_id"`
	Decision     string   `json:"decision"`
	MatchID      string   `json:"match_id,omitempty"`
	MergeAliases []string `json:"merge_aliases,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

func parseResolverOutput(raw string) ([]resolverDecision, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if raw[0] == '[' {
		var arr []resolverDecision
		if err := json.Unmarshal([]byte(raw), &arr); err != nil {
			return nil, err
		}
		return arr, nil
	}
	var wrap struct {
		Decisions []resolverDecision `json:"decisions"`
		Results   []resolverDecision `json:"results"`
	}
	if err := json.Unmarshal([]byte(raw), &wrap); err != nil {
		return nil, err
	}
	if len(wrap.Decisions) > 0 {
		return wrap.Decisions, nil
	}
	return wrap.Results, nil
}

func normalizeDecision(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "match":
		return "match"
	case "new":
		return "new"
	default:
		return "ambiguous"
	}
}

// candidateID stamps a stable per-call ID (cand-0, cand-1, …)
// the LLM echoes back so we can correlate decisions even when
// the model emits them out of order.
func candidateID(i int) string {
	return fmt.Sprintf("cand-%d", i)
}

// aliasContains scans a JSONB-marshalled aliases payload for the
// presence of `name`. JSONB is the source of truth on the row,
// so we tolerate either ["a","b"] or [{"alias":"a"}] shapes.
// Errors / odd shapes return false (safe — orchestrator may add
// a duplicate alias which the AddAlias SQL guard then no-ops).
func aliasContains(payload []byte, name string) bool {
	if len(payload) == 0 {
		return false
	}
	var arr []any
	if err := json.Unmarshal(payload, &arr); err != nil {
		return false
	}
	for _, v := range arr {
		switch t := v.(type) {
		case string:
			if t == name {
				return true
			}
		case map[string]any:
			if s, ok := t["alias"].(string); ok && s == name {
				return true
			}
		}
	}
	return false
}

// levenshtein returns the edit distance between a and b. Small,
// allocation-light implementation (single-row DP) — corpus
// vocabulary terms are short (canonical_name typically < 64
// chars) so we don't need the more elaborate two-row variant.
func levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min3(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// cosineSim is the cosine similarity of two vectors, and 0 when one is
// missing or their lengths differ.
func cosineSim(a, b []float32) float32 {
	if len(a) == 0 || len(b) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		da, db := float64(a[i]), float64(b[i])
		dot += da * db
		na += da * da
		nb += db * db
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return float32(dot / (math.Sqrt(na) * math.Sqrt(nb)))
}
