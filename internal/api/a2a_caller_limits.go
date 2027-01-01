package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The default rate of a caller key: a key with a workflow list and no rate
// limit of its own (#617). A caller that asks 12 questions one after another
// makes about 24 requests (a submit and a stream each).
const (
	a2aDefaultRateRPS   = 1
	a2aDefaultRateBurst = 10
)

// a2aCallerLimits bounds what one key may make an A2A agent do (#617;
// a2a-expert-federation-design.md, amendment 2026-11-06). It runs behind
// a2aScopeGuard, so the project and workflow checks have passed:
//
//   - every agent route but the public card: a key with a workflow list and
//     no rate limit of its own gets the default rate (a key's own limit is
//     applied by AuthMiddleware);
//   - POST .../tasks: 402 once the key's attributed spend reaches its
//     budget_cap_usd, and 429 once the key has created the workflow's
//     a2a.dailyQuotaPerKey tasks since 00:00 UTC. A spend or count that
//     cannot be read refuses the submit (503): the caller is external.
//
// A request without a database key row (auth off, static or admin keys)
// passes: auth off admits anyone, and the others are the operator's own.
func (s *Server) a2aCallerLimits(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/a2a/v1/agents/"), "/", 3)
		if len(parts) < 2 || (len(parts) == 3 && parts[2] == "card") {
			next(w, r)
			return
		}
		key := a2aKeyRow(r)
		if key == nil {
			next(w, r)
			return
		}
		if len(key.AllowedWorkflows) > 0 && (key.RateLimitRPS == nil || key.RateLimitBurst == nil) {
			limited := *key
			rps, burst := a2aDefaultRateRPS, a2aDefaultRateBurst
			limited.RateLimitRPS, limited.RateLimitBurst = &rps, &burst
			if enforceKeyRateLimit(w, s.apiKeyLimiter, s.rateLimitMetrics, &limited) {
				return
			}
		}
		if r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "tasks" {
			release, ok := s.a2aSubmitAllowed(w, r, key, parts[0], parts[1])
			defer release()
			if !ok {
				return
			}
		}
		next(w, r)
	}
}

// a2aSubmitAllowed applies the budget and the daily quota to one submit. It
// writes the refusal and returns false when the submit must not proceed. The
// caller always calls release, after the task is stored.
func (s *Server) a2aSubmitAllowed(w http.ResponseWriter, r *http.Request, key *persistence.APIKey, projectID, workflowID string) (release func(), ok bool) {
	release, refusal, err := s.keyMayStart(r.Context(), key, projectID, "")
	if err != nil {
		s.logger.Warn().Err(err).Str("api_key_id", key.ID).Msg("a2a submit: budget-cap spend lookup failed; refusing")
		respondError(w, http.StatusServiceUnavailable, "BUDGET_UNAVAILABLE", "the key's spend cannot be read; try again later")
		return release, false
	}
	if refusal != "" {
		respondError(w, http.StatusPaymentRequired, "BUDGET_EXCEEDED", refusal)
		return release, false
	}
	if s.taskRepo == nil {
		return release, true
	}
	quota := registry.DefaultA2ADailyQuotaPerKey
	if s.projectRegistry != nil {
		if wf := s.projectRegistry.GetWorkflow(workflowID); wf != nil {
			quota = wf.A2A.EffectiveDailyQuotaPerKey()
		}
	}
	since := utcDayStart(time.Now())
	n, err := s.taskRepo.Count(r.Context(), persistence.TaskFilter{
		ProjectID: &projectID, WorkflowID: &workflowID, CreatedByAPIKeyID: &key.ID, CreatedSince: &since,
	})
	if err != nil {
		s.logger.Warn().Err(err).Str("api_key_id", key.ID).Msg("a2a submit: daily quota count failed; refusing")
		respondError(w, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "the key's daily count cannot be read; try again later")
		return release, false
	}
	if n >= int64(quota) {
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(since.Add(24*time.Hour)).Seconds())+1))
		respondError(w, http.StatusTooManyRequests, "QUOTA_EXCEEDED", "daily task quota for this workflow reached; it resets at 00:00 UTC")
		return release, false
	}
	return release, true
}

// keyMayStart reports whether key may start one more task in projectID.
// refusal says why not. A capped key is counted with what it has spent plus
// what each of its open tasks is taken to cost (budget.ReservationEstimateUSD,
// as the project's hard cap counts a running task), so a key cannot queue work
// far over its cap before the first task reports a cost (GitHub #1757). A key
// under its cap with nothing open always gets its next task.
//
// The key's other starts wait until release is called, which the caller does
// when its request ends, after the task is stored: else calls at the same moment all count the same
// open tasks. release is never nil. One daemon only: the lock is in memory.
//
// A repeat of a request that already made its task (idempotencyKey) starts
// nothing, so it is held to the spent money only.
// see LLD § https://docs.vornik.io, amendment 2026-12-31 (#1757)
func (s *Server) keyMayStart(ctx context.Context, key *persistence.APIKey, projectID, idempotencyKey string) (release func(), refusal string, err error) {
	release = func() {}
	if key.BudgetCapUSD == nil || s.llmUsageRepo == nil {
		return release, "", nil
	}
	lock, _ := s.keyStartLocks.LoadOrStore(key.ID, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	release = mu.Unlock

	over, spent, err := s.keySpendOverCap(ctx, key)
	if err != nil {
		return release, "", err
	}
	if over {
		return release, fmt.Sprintf("key budget cap $%.4f reached (spent $%.4f)", *key.BudgetCapUSD, spent), nil
	}
	if s.taskRepo == nil {
		return release, "", nil
	}
	if idempotencyKey != "" {
		if made, err := s.taskRepo.GetByIdempotencyKey(ctx, projectID, idempotencyKey); err == nil && made != nil {
			return release, "", nil
		}
	}
	open, err := s.taskRepo.Count(ctx, persistence.TaskFilter{CreatedByAPIKeyID: &key.ID, Statuses: persistence.CancellableTaskStatuses()})
	if err != nil {
		return release, "", fmt.Errorf("count the key's open tasks: %w", err)
	}
	var project *registry.Project
	if s.projectRegistry != nil {
		project = s.projectRegistry.GetProject(projectID)
	}
	if held := float64(open) * budget.ReservationEstimateUSD(project); spent+held >= *key.BudgetCapUSD {
		return release, fmt.Sprintf("key budget cap $%.4f reached (spent $%.4f, and $%.4f held for %d open tasks); wait until one ends or cancel one",
			*key.BudgetCapUSD, spent, held, open), nil
	}
	return release, "", nil
}

// keyCapAllowsTask applies the key's own cap to POST /projects/{p}/tasks and to
// the routes that run finished work again: retry, retry from a step, fork
// (GitHub #1506; they let a key at its cap go on spending). It writes the
// refusal and returns false when the key may not start one more task
// (keyMayStart). As for a delegation, a spend that cannot be read lets the
// task through: the project's own limits still apply. The caller defers
// release.
func (s *Server) keyCapAllowsTask(w http.ResponseWriter, r *http.Request, projectID, idempotencyKey string) (release func(), ok bool) {
	key := a2aKeyRow(r)
	if key == nil {
		return func() {}, true
	}
	release, refusal, err := s.keyMayStart(r.Context(), key, projectID, idempotencyKey)
	if err != nil {
		s.logger.Warn().Err(err).Str("api_key_id", key.ID).
			Msg("key cap: the key's spend could not be read; allowing (project budget gate still applies)")
	}
	if refusal != "" {
		respondError(w, http.StatusPaymentRequired, "BUDGET_EXCEEDED", refusal)
	}
	return release, refusal == ""
}

// a2aKeyRow is the request's database key row, or nil.
func a2aKeyRow(r *http.Request) *persistence.APIKey {
	id := IdentityFromContext(r.Context())
	if id == nil {
		return nil
	}
	row, _ := id.Extra[auth.ExtraDBKeyRow].(*persistence.APIKey)
	return row
}

// utcDayStart is 00:00 UTC of t's UTC day: the daily quota's window start.
func utcDayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}
