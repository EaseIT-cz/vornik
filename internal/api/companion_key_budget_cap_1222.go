package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1222 (per-project API keys design, amendment 2026-12-21): a key's
// lifetime spending cap is changed after minting, by anyone who may mint a
// companion key in its project. No database key reaches the route (C3 for a
// plain key, the companion allowlist, the agent routes), so a key never
// changes its own cap.

// ErrBudgetCapInvalid is returned for a cap that is not finite and above 0.
// NaN would make the gate's spent >= cap always false: a key that reads
// capped and is never refused.
var ErrBudgetCapInvalid = errors.New("budget cap must be a finite amount above 0 USD (clear it for no cap)")

// ErrKeyRevoked is returned for a revoked key, whose cap is not changed (code
// review 58c7 F1).
var ErrKeyRevoked = errors.New("the key is revoked")

// SetCompanionKeyBudgetCap sets (or, with nil, clears) a key's cap and audits
// it as companion.key.budget_cap. The API route and the console's Keys page
// both call it.
func SetCompanionKeyBudgetCap(ctx context.Context, keys persistence.APIKeyRepository, audit persistence.AdminAuditRepository,
	key *persistence.APIKey, capUSD *float64, by, source string, r *http.Request) error {
	if key.RevokedAt != nil {
		return ErrKeyRevoked
	}
	if capUSD != nil && (math.IsNaN(*capUSD) || math.IsInf(*capUSD, 0) || *capUSD <= 0) {
		return ErrBudgetCapInvalid
	}
	if err := keys.UpdateBudgetCap(ctx, key.ID, capUSD); err != nil {
		return err
	}
	if audit != nil {
		before, _ := json.Marshal(map[string]*float64{"budget_cap_usd": key.BudgetCapUSD})
		after, _ := json.Marshal(map[string]*float64{"budget_cap_usd": capUSD})
		actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := audit.Insert(actx, &persistence.AdminAuditEntry{
			ID:        persistence.GenerateID("admaud"),
			Principal: by,
			Source:    source,
			Action:    "companion.key.budget_cap",
			Target:    key.ID,
			Before:    string(before),
			After:     string(after),
			IP:        clientIPFromRequest(r),
			UserAgent: r.UserAgent(),
		}); err != nil {
			log.Warn().Err(err).Str("action", "companion.key.budget_cap").Msg("companion key: audit row not written")
		}
	}
	key.BudgetCapUSD = capUSD
	return nil
}

// keyBudgetView is a key's cap and the spend the gate counts (keySpend);
// spend is omitted when it cannot be read, never shown as 0.
type keyBudgetView struct {
	ID             string   `json:"id"`
	BudgetCapUSD   *float64 `json:"budgetCapUsd"`
	BudgetSpentUSD *float64 `json:"budgetSpentUsd,omitempty"`
}

// keySpendView is keySpend for display: nil when there is no usage
// repository or the read fails.
func (s *Server) keySpendView(ctx context.Context, key *persistence.APIKey) *float64 {
	if s.llmUsageRepo == nil || key == nil {
		return nil
	}
	spent, err := s.keySpend(ctx, key)
	if err != nil {
		s.logger.Warn().Err(err).Str("api_key_id", key.ID).Msg("key spend: read failed; the spend is not shown")
		return nil
	}
	return &spent
}

// UpdateAPIKeyBudgetCap handles PUT /api/v1/projects/{p}/keys/{kid}/budget,
// body {"budgetCapUsd": 40} or {"budgetCapUsd": null}.
func (s *Server) UpdateAPIKeyBudgetCap(w http.ResponseWriter, r *http.Request, keyID string) {
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED", "api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	var req map[string]json.RawMessage
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", `body must be {"budgetCapUsd": <USD above 0> or null}: `+err.Error())
		return
	}
	raw, present := req["budgetCapUsd"]
	if !present {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", `send budgetCapUsd; null clears the cap`)
		return
	}
	var capUSD *float64
	if err := json.Unmarshal(raw, &capUSD); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "budgetCapUsd must be a number or null")
		return
	}
	// IDOR guard, as allow-push and workflows: the key must be this project's.
	key, err := s.apiKeyRepo.GetByID(r.Context(), keyID)
	if err != nil || key == nil || key.ProjectID != projectID {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	if !s.requireKeyManager(w, r, key) {
		return
	}
	if err := SetCompanionKeyBudgetCap(r.Context(), s.apiKeyRepo, s.adminAuditRepo, key, capUSD, callerForAudit(r), "api", r); err != nil {
		if errors.Is(err, ErrKeyRevoked) {
			respondError(w, http.StatusConflict, "ALREADY_REVOKED", "cannot change the cap of a revoked key")
			return
		}
		if errors.Is(err, persistence.ErrAPIKeyNotFound) {
			respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
			return
		}
		if errors.Is(err, ErrBudgetCapInvalid) {
			respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
			return
		}
		s.logger.Warn().Err(err).Str("project", projectID).Str("key", keyID).Msg("api-key: update budget cap failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to update the budget cap")
		return
	}
	view := keyBudgetView{ID: key.ID, BudgetCapUSD: key.BudgetCapUSD}
	if s.credentialUse(r).Sees(key.ID) { // #1407
		view.BudgetSpentUSD = s.keySpendView(r.Context(), key)
	}
	respondJSON(w, http.StatusOK, view)
}
