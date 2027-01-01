package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/persistence"
)

// memoryEmbeddingKeyEnv is the env var the memory embedding API key is
// externalised to (secrets/memory.env), referenced from config.yaml as
// ${VORNIK_MEMORY_EMBEDDING_API_KEY}. The daemon self-sources secrets/*.env
// at load (internal/config/secrets_env.go), so it resolves on every
// deployment after a restart — same model as chat.env.
const memoryEmbeddingKeyEnv = "VORNIK_MEMORY_EMBEDDING_API_KEY"

// SetupMemoryValidate handles POST /api/v1/setup/session/{id}/memory/validate.
// It probes the proposed embedding endpoint and returns a structured result
// for inline render. A disabled proposal short-circuits to Skipped.
func (s *Server) SetupMemoryValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.setupSessions == nil || s.setupMemoryValidator == nil {
		respondError(w, http.StatusServiceUnavailable, "SETUP_NOT_CONFIGURED", "memory validate not wired")
		return
	}
	sess, ok := s.loadOwnedSetupSession(w, r)
	if !ok {
		return
	}
	limitJSONBody(w, r)
	proposal, _, err := decodeSetupMemoryProposal(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "BAD_BODY", err.Error())
		return
	}
	keySource := s.resolveSetupEmbeddingKey(&proposal)
	proposal.MayShorten = true // the commit saves the setting it needs
	result := s.setupMemoryValidator.Validate(r.Context(), proposal)
	result.EmbeddingKeySource = keySource
	sess.CurrentStep = "configure-memory"
	sess.ProposedConfig = setupMemoryProposalJSON(proposal)
	sess.ValidationResults = setupMemoryResultJSON(result)
	if err := s.setupSessions.Update(r.Context(), sess); err != nil {
		respondError(w, http.StatusInternalServerError, "SESSION_UPDATE", err.Error())
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// SetupMemoryCommit handles POST /api/v1/setup/session/{id}/memory/commit.
// Re-validates (gate on EmbeddingOK when enabled unless force=true), writes
// the embedding key secret + patches memory.* into config.yaml, advances the
// session to complete. A disabled proposal just writes memory.enabled=false.
func (s *Server) SetupMemoryCommit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.setupSessions == nil || s.setupMemoryValidator == nil || s.setupConfigPath == "" || s.setupSecretsDir == "" {
		respondError(w, http.StatusServiceUnavailable, "SETUP_NOT_CONFIGURED", "memory commit not wired")
		return
	}
	sess, ok := s.loadOwnedSetupSession(w, r)
	if !ok {
		return
	}
	limitJSONBody(w, r)
	proposal, force, err := decodeSetupMemoryProposal(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "BAD_BODY", err.Error())
		return
	}

	keySource := s.resolveSetupEmbeddingKey(&proposal)
	proposal.MayShorten = true // the commit saves the setting it needs
	result := s.setupMemoryValidator.Validate(r.Context(), proposal)
	result.EmbeddingKeySource = keySource
	// Neither is a probe that failed, so force does not pass them:
	// keyword_only with an embedding field contradicts itself (#940), and a
	// width the column cannot store fails on every write (#1191).
	if hasMemoryFailure(result, "keyword_only_with_embedding") || hasMemoryFailure(result, onboarding.FailureEmbeddingWidth) {
		respondJSON(w, http.StatusBadRequest, result)
		return
	}
	if proposal.Enabled && !result.KeywordOnly && !result.EmbeddingOK && !force {
		respondJSON(w, http.StatusBadRequest, result)
		return
	}
	content, err := os.ReadFile(s.setupConfigPath)
	if err != nil && !os.IsNotExist(err) {
		respondError(w, http.StatusInternalServerError, "CONFIG_READ", err.Error())
		return
	}
	shorten := false
	if proposal.Enabled {
		proposal.EmbeddingDimension, shorten = EmbeddingWidthToSave(content, proposal.EmbeddingModel, proposal.EmbeddingDimension, result)
	}
	runningModel := ""
	if s.config != nil {
		runningModel = s.config.Memory.EmbeddingModel
	}

	secretPath := ""
	if proposal.Enabled && strings.TrimSpace(proposal.EmbeddingAPIKey) != "" {
		secretPath, err = onboarding.WriteEnvSecret(s.setupSecretsDir, "memory.env", memoryEmbeddingKeyEnv, proposal.EmbeddingAPIKey)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "SECRET_WRITE", err.Error())
			return
		}
	}

	if err := writeMemoryConfig(r.Context(), s.setupConfigPath, secretPath, proposal, shorten); err != nil {
		respondSetupWriteError(w, err)
		return
	}

	// Turning memory off needs the restart too, when the running daemon has
	// it on (GitHub #1183).
	restart := proposal.Enabled || (s.config != nil && s.config.Memory.Enabled)
	if restart {
		s.setupSaved.Store(true)
	}
	sess.CurrentStep = onboarding.StepComplete
	sess.ProposedConfig = setupMemoryProposalJSON(proposal)
	sess.ValidationResults = setupMemoryResultJSON(result)
	if err := s.setupSessions.Update(r.Context(), sess); err != nil {
		respondError(w, http.StatusInternalServerError, "SESSION_UPDATE",
			fmt.Sprintf("memory config written to %s but session update failed: %v (on-disk state is authoritative)", s.setupConfigPath, err))
		return
	}

	notice := ""
	if proposal.Enabled && !proposal.KeywordOnly {
		notice = ReembedNotice(r.Context(), s.setupEmbeddedProjects, runningModel, proposal.EmbeddingModel, ReembedYourself)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"committed":            true,
		"reembed_notice":       notice,
		"restart_required":     restart,
		"memory_enabled":       proposal.Enabled,
		"secret_path":          secretPath,
		"embedding_key_source": keySource,
	})
}

// writeMemoryConfig patches memory.* into config.yaml via the comment-
// preserving writer with backup/restore on failure. When memory is disabled
// it writes only memory.enabled=false. When enabled it writes endpoint,
// model, dimension, shortening and (when a key was provided) the env-placeholder
// api_key. The secret is never rolled back (reused on retry).
func writeMemoryConfig(ctx context.Context, configPath, secretPath string, p onboarding.MemoryConfigProposal, shorten bool) error {
	patches := []configPatch{{"memory.enabled", p.Enabled}}
	// Keyword-only memory writes no embedding keys (GitHub #940).
	if p.Enabled && !p.KeywordOnly {
		patches = append(patches,
			configPatch{"memory.embedding_provider", p.EmbeddingProvider},
			configPatch{"memory.embedding_endpoint", p.EmbeddingEndpoint},
			configPatch{"memory.embedding_model", p.EmbeddingModel},
			configPatch{"memory.embedding_dimension", p.EmbeddingDimension},
			// Written false too, so a model that needs no shortening clears it.
			configPatch{"memory.embedding_shorten", shorten},
			configPatch{"memory.bedrock.region", p.BedrockRegion},
		)
		if strings.TrimSpace(secretPath) != "" {
			patches = append(patches, configPatch{"memory.embedding_api_key", "${" + memoryEmbeddingKeyEnv + "}"})
		}
	}
	return patchSetupConfig(ctx, configPath, patches)
}

// loadOwnedSetupSession resolves the session id from the path, loads it, and
// enforces operator ownership. On any failure it writes the response and
// returns ok=false so the caller returns immediately.
func (s *Server) loadOwnedSetupSession(w http.ResponseWriter, r *http.Request) (*persistence.InstallationOnboardingSession, bool) {
	id := setupSessionIDFromPath(r.URL.Path)
	if id == "" {
		respondError(w, http.StatusBadRequest, "BAD_PATH", "session id required")
		return nil, false
	}
	sess, err := s.setupSessions.Get(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusNotFound, "SESSION_NOT_FOUND", err.Error())
		return nil, false
	}
	if !s.setupSessionOwnedByRequest(r, sess) {
		respondError(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session not found")
		return nil, false
	}
	return sess, true
}

// hasMemoryFailure reports whether a validation result carries the named
// failure.
func hasMemoryFailure(res onboarding.MemoryValidationResult, name string) bool {
	for _, f := range res.Failures {
		if f.Name == name {
			return true
		}
	}
	return false
}

func decodeSetupMemoryProposal(r *http.Request) (onboarding.MemoryConfigProposal, bool, error) {
	ct := r.Header.Get("Content-Type")
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	if ct == "" || strings.EqualFold(ct, "application/json") {
		var body struct {
			onboarding.MemoryConfigProposal
			Force bool `json:"force"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, defaultJSONBodyLimit)).Decode(&body); err != nil {
			return onboarding.MemoryConfigProposal{}, false, fmt.Errorf("invalid JSON body")
		}
		return body.MemoryConfigProposal, body.Force, nil
	}
	if err := r.ParseForm(); err != nil {
		return onboarding.MemoryConfigProposal{}, false, fmt.Errorf("invalid form body")
	}
	enabled, _ := strconv.ParseBool(r.FormValue("enabled"))
	force, _ := strconv.ParseBool(r.FormValue("force"))
	dim, _ := strconv.Atoi(r.FormValue("embedding_dimension"))
	keywordOnly, _ := strconv.ParseBool(r.FormValue("keyword_only"))
	return onboarding.MemoryConfigProposal{
		Enabled:            enabled,
		EmbeddingProvider:  r.FormValue("embedding_provider"),
		EmbeddingEndpoint:  r.FormValue("embedding_endpoint"),
		EmbeddingAPIKey:    r.FormValue("embedding_api_key"),
		EmbeddingModel:     r.FormValue("embedding_model"),
		BedrockRegion:      r.FormValue("bedrock_region"),
		EmbeddingDimension: dim,
		KeywordOnly:        keywordOnly,
	}, force, nil
}

// setupMemoryProposalJSON is the proposal as the session row keeps it: never
// the key (GitHub #1232).
func setupMemoryProposalJSON(p onboarding.MemoryConfigProposal) []byte {
	p.EmbeddingAPIKey = ""
	b, _ := json.Marshal(p)
	return b
}

func setupMemoryResultJSON(r onboarding.MemoryValidationResult) []byte {
	b, _ := json.Marshal(r)
	return b
}
