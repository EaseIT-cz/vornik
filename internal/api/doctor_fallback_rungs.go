package api

// Doctor check: fallback_rungs.
//
// A model fallback that dies before it can attempt inference is not a fallback.
//
// MEASURED 2026-08-26, outreach-discover over 30 days — every
// `discover_model_fallback` hop on `gemma4:26b`:
//
//	discover_model_fall…  scout  gemma4:26b  failed=1  0.9s  container_non_zero_exit
//	discover_model_fall…  scout  gemma4:26b  failed=1  0.8s  container_non_zero_exit
//	discover_model_fall…  scout  gemma4:26b  failed=1  1.0s  container_non_zero_exit
//	discover_model_fall…  scout  gemma4:26b  failed=1  0.0s  container_non_zero_exit
//
// 4 of 4, all sub-second. Re-measured 2026-09-03: same rung, now classified
// `model_unhealthy`, and the reason is plain — `MODEL_UNHEALTHY: model
// "gemma4:26b" on route "agent" circuit open (open since 2026-08-23T01:54:15)`.
// The sub-second exits were the breaker refusing INSTANTLY, which is why they
// never looked like inference. So the `scout` role has had a fallback rung that
// has not worked once in eleven days, and the ladder silently walks past it to
// the next hop.
//
// WHY THE EXISTING CHECK CANNOT SEE THIS. `agent_model_circuits` reads the LIVE
// in-memory breaker, so it answers "is this circuit open right now". After a
// daemon restart every breaker starts closed and only reopens on the next
// attempt, so a rung that has failed every attempt for eleven days can read
// perfectly healthy between the restart and the next call. Live state is not
// history.
//
// So this check reads the LEDGER instead: a fallback step with attempts and no
// successes over the window. That is the same principle `connector_auth` states
// for credentials — a configured value is a statement of intent, never evidence
// of behaviour. A configured fallback rung is intent; `execution_step_outcomes`
// is behaviour.
//
// Backlog: "P2 — The gemma4 model fallback fails 4 of 4 in under a second, so
// that rung never runs (2026-08-26)".

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/registry"
)

const (
	// fallbackRungWindow is how far back rung outcomes are counted. 30 days
	// because a fallback rung is by definition rare — it runs only when the
	// primary already failed — so a short window would report "no data" for a
	// rung that is genuinely dead and simply not reached often.
	fallbackRungWindow = 30 * 24 * time.Hour
	// The attempt floor is doctor.thresholds.fallback_rung_min_attempts as of
	// 2026-09-13, defaulting to config.DefaultFallbackRungMinAttempts (two:
	// one failure is a bad day, and waiting for more than two on a path this
	// rare would mean never reporting).

	// noDeadRungsMessage is the OK verdict when the window holds no dead rung;
	// shared by the handler's early return (before any join work) and the pure
	// evaluator so the wording has one home.
	noDeadRungsMessage = "no fallback rung has failed before inference on every attempt in the last 30 days"
)

// unreachedInferenceClasses are the failure classes that mean the rung never
// got to make its model call — image, env, entrypoint, a missing mount, or a
// breaker refusing before the request.
//
// THE DISTINCTION IS THE WHOLE CHECK, and getting it wrong would rebuild the
// defect this doctor exists to report. A rung that RAN and was then judged —
// hallucinated_claim, verifier_warn, prompt_token_budget, context_timeout,
// plausibility_violation — is a rung that works and produced bad output. That is
// a quality problem for a different surface. Counting it here would report
// thirteen "dead" rungs on a deployment that has one or two, and a check that
// cries wolf is one that gets muted — which is how the original 4-of-4 went
// unnoticed for eleven days in the first place.
//
// Anything unrecognised is EXCLUDED rather than included: a new class this list
// has not learned about is more likely to be a new way of running badly than a
// new way of not running at all, and a false ERROR costs more than a missed one
// on a check whose whole value is that it is quiet until it is not.
var unreachedInferenceClasses = []string{
	"model_unhealthy",
	"container_non_zero_exit",
	"container_start_failed",
	"container_killed",
	"container_wait_failed",
	"llm_call_failed",
	"missing_prerequisite",
}

// modelPathClasses are the failure classes that are about the model itself:
// the breaker held the model unhealthy (model_unhealthy) or a request reached
// it and failed upstream (llm_call_failed). Only for these does "the model has
// succeeded since" clear a rung, because that later success contradicts the
// cause. A rung that dies in the container or on a prerequisite failed for a
// reason the model's health elsewhere says nothing about (#703 review).
var modelPathClasses = map[string]bool{
	"model_unhealthy": true,
	"llm_call_failed": true,
}

// deadFallbackRung is one fallback step that has never succeeded in the window.
type deadFallbackRung struct {
	stepID     string
	role       string
	model      string
	attempts   int
	lastClass  string
	lastFailed time.Time
	// refused counts attempts the breaker rejected BEFORE any request
	// (model_unhealthy); calledAndFailed counts requests that were made and
	// failed upstream (llm_call_failed). The remainder of attempts is the
	// environment: a container or prerequisite failure that never reached the
	// model-call code path at all.
	refused         int
	calledAndFailed int
	// avgDuration is the mean recorded duration over the window. Sub-second is
	// a refusal; tens of seconds is a call that was made.
	avgDuration time.Duration
}

// checkFallbackRungs reports configured fallback rungs that have attempted and
// never once succeeded.
//
// Since 2026-11-10 (GitHub #703) the verdict joins the ledger against what is
// TRUE NOW: a rung whose (role, model) fallback binding no longer exists in
// the resolved configuration is history, and a still-configured rung whose
// model has succeeded since its last failure is history until next reached.
// Before the join, an operator who fixed the config kept an ERR for up to the
// full 30-day window — an alarm a fix does not clear teaches the operator to
// ignore the row.
func (h *DoctorHandlers) checkFallbackRungs(ctx context.Context) DoctorCheck {
	const name = "fallback_rungs"
	if h == nil || h.db == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no database; skipping"}
	}

	rungs, err := h.queryDeadFallbackRungs(ctx)
	if err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("fallback rung query failed: %v", err)}
	}
	if len(rungs) == 0 {
		// Nothing to join: skip the working-models query and the whole-registry
		// load entirely — both exist only to classify dead rungs (#703 review).
		return DoctorCheck{Name: name, Status: "OK", Message: noDeadRungsMessage}
	}
	modelLastOK, err := queryWorkingModels(ctx, h.db, time.Now().Add(-fallbackRungWindow))
	if err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("fallback rung model query failed: %v", err)}
	}
	items, status, message := evaluateFallbackRungs(rungs, h.configuredFallbackBindings(), modelLastOK)
	return DoctorCheck{Name: name, Status: status, Message: message, Items: items}
}

// configuredFallbackBindings answers "is (role, model) still a configured
// fallback binding": true when some swarm role names that model as its
// modelFallback. Nil when the configuration cannot be read (no config dir
// wired, or the registry failed to load) — the verdict then treats every rung
// as still configured and says so, rather than claiming a join it did not do.
//
// The join is per-ROLE on purpose. Chat-router fallbacks are chat-proxy
// failover, not a role's ladder rung. Counting them would keep a rung
// "configured" after its role's own binding moved — the #703 case (the
// zai.glm-5.3 rung read dead for weeks after every role binding moved).
func (h *DoctorHandlers) configuredFallbackBindings() func(role, model string) bool {
	if h == nil || h.configDir == "" {
		return nil
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, swarm := range reg.ListSwarms() {
		for _, role := range swarm.Roles {
			if role.ModelFallback != "" {
				set[role.Name+"\x00"+role.ModelFallback] = true
			}
		}
	}
	return func(role, model string) bool { return set[role+"\x00"+model] }
}

// queryWorkingModels returns, per model, the newest 'ok' outcome inside the
// window — the ledger's evidence that a model demonstrably works. A dead rung
// whose model has an ok NEWER than the rung's last failure is history, not a
// live fault (#703). Portable SQL: GROUP BY / MAX are driver-neutral; on
// SQLite recorded_at is the fixed-width UTC text sqliteTime writes (the
// 2026-10-01 data migration rewrote older rows), so the lexicographic MAX is
// chronological.
func queryWorkingModels(ctx context.Context, db *sql.DB, since time.Time) (map[string]time.Time, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT model, MAX(recorded_at)
		  FROM execution_step_outcomes
		 WHERE recorded_at >= $1 AND model <> '' AND outcome = 'ok'
		 GROUP BY model`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := map[string]time.Time{}
	for rows.Next() {
		var model string
		// MAX(timestamptz) comes back as a time.Time on Postgres and as the
		// RFC3339Nano text on SQLite; timestampValue normalises both.
		var last any
		if err := rows.Scan(&model, &last); err != nil {
			return nil, err
		}
		out[model] = timestampValue(last)
	}
	return out, rows.Err()
}

// evaluateFallbackRungs turns the query result into the check's verdict.
//
// Each dead rung lands in one of three places after the join against now
// (#703): LIVE (still configured, and the model has shown no success since
// the rung's last failure — the ladder is walking past a hop that cannot
// work), HISTORICAL (still configured, but the model has succeeded since the
// last failure — history until the rung is next reached), or STALE (the
// (role, model) binding no longer exists in the resolved configuration — the
// ledger remembering a fixed config). The three slices below ARE the
// classification; nothing else names the classes.
//
// Split from the query so the DECISION is testable without a database — the
// same split connector_auth uses, and for the same reason: the interesting part
// of a doctor check is what it concludes, not how it reads rows.
//
// isConfigured answers whether (role, model) is still a configured fallback
// binding; nil means the configuration could not be read, in which case every
// rung is treated as still configured and the message says so. modelLastOK
// maps a model to its newest 'ok' outcome in the window; a rung whose model
// has an ok after its last failure is historical, not live.
func evaluateFallbackRungs(rungs []deadFallbackRung, isConfigured func(role, model string) bool, modelLastOK map[string]time.Time) (items []string, status, message string) {
	if len(rungs) == 0 {
		return nil, "OK", noDeadRungsMessage
	}

	var live, historical, stale []deadFallbackRung
	for _, r := range rungs {
		switch {
		case isConfigured != nil && !isConfigured(r.role, r.model):
			stale = append(stale, r)
		default:
			// Demote to history only if every attempt failed on the model path
			// (the last class and the refused + called-and-failed counts both say
			// so; a mixed rung keeps an environment cause the model's health
			// cannot clear, review ffda F1), its last-failed time is known, and
			// the model has since succeeded. An env-class rung never reaches the model, so the model
			// working elsewhere proves nothing about it; an unknown last-failed
			// cannot be compared (ok.After(zeroTime) is always true). Both stay
			// live — #703 review.
			demote := false
			if !r.lastFailed.IsZero() && modelPathClasses[r.lastClass] && r.refused+r.calledAndFailed == r.attempts {
				if ok, worked := modelLastOK[r.model]; worked && ok.After(r.lastFailed) {
					demote = true
				}
			}
			if demote {
				historical = append(historical, r)
			} else {
				live = append(live, r)
			}
		}
	}

	items = make([]string, 0, len(live)+len(historical))
	for _, r := range live {
		class := r.lastClass
		if class == "" {
			class = "unclassified"
		}
		role := r.role
		if role == "" {
			role = "—"
		}
		items = append(items, fmt.Sprintf(
			"[ERROR] %s (role %s, model %s) — %d attempts, 0 reached inference in 30d (%s; avg %s); last failed %s as %s",
			r.stepID, role, r.model, r.attempts, rungPopulations(r),
			rungSeconds(r.avgDuration),
			formatLastFailed(r.lastFailed), class))
	}
	for _, r := range historical {
		class := r.lastClass
		if class == "" {
			class = "unclassified"
		}
		role := r.role
		if role == "" {
			role = "—"
		}
		items = append(items, fmt.Sprintf(
			"[WARNING] %s (role %s, model %s) — last failed %s as %s, but the model has succeeded since (newest ok %s): history until the rung is next reached",
			r.stepID, role, r.model,
			formatLastFailed(r.lastFailed), class,
			modelLastOK[r.model].Format(time.RFC3339)))
	}

	// Denominator first (tenets §4): how many dead rungs were examined and how
	// many are still configured — not only how many were found.
	switch isConfigured {
	case nil:
		message = fmt.Sprintf("%d dead fallback rung(s) in the last 30 days (current configuration not read; all treated as still configured)", len(rungs))
	default:
		message = fmt.Sprintf("%d dead fallback rung(s) in the last 30 days: %d still configured, %d no longer configured for their role",
			len(rungs), len(live)+len(historical), len(stale))
	}

	// One live rung keeps the check at ERROR, whatever else the window holds.
	status = "ERROR"
	switch {
	case len(live) > 0:
		message += liveRungsMessage(live)
	case len(historical) > 0:
		status = "WARNING"
		message += "; none is a live fault: each remaining rung's model has succeeded since its last failure — re-check when one is next reached"
	default:
		status = "OK"
		// Every dead rung is stale: name them, so a mass-stale OK verdict is
		// auditable from doctor output alone — a partial config load that marks
		// everything stale would otherwise clear live faults silently (#703 review).
		ids := make([]string, 0, len(stale))
		for _, r := range stale {
			ids = append(ids, r.stepID)
		}
		message += fmt.Sprintf("; none remains configured (%s) — checked against the current configuration, these are history rather than a fault",
			strings.Join(ids, ", "))
	}
	return items, status, message
}

// liveRungsMessage is the pre-#703 verdict body, computed over the LIVE rungs
// only: the single-model clause and the refused/called populations name the
// remedy for the actionable set, and a historical or stale rung must not drag
// them toward its own (absent) cause.
func liveRungsMessage(live []deadFallbackRung) string {
	models := map[string]int{}
	var refused, called, attempts int
	for _, r := range live {
		if r.model != "" {
			models[r.model]++
		}
		refused += r.refused
		called += r.calledAndFailed
		attempts += r.attempts
	}
	msg := fmt.Sprintf(
		"; %d never reached inference and remain configured — the ladder is walking past them, "+
			"so the retry budget is spent on hops that cannot work", len(live))
	// Name the model when one accounts for every dead rung. That is the actual
	// fault — several rungs failing is usually ONE model being unavailable, and
	// pointing at the model is what turns a list into an action.
	if len(models) == 1 {
		for m := range models {
			msg += fmt.Sprintf("; all of them on %q, so the model is the fault rather than the rungs", m)
		}
	}
	// REFUSED and CALLED-AND-FAILED are opposite remedies, so the message says
	// which it is (backlog 2026-09-04). Reported as one population, seven
	// refused rungs on zai.glm-5 read as "the rung cannot reach the model" and
	// sent the operator to credentials and endpoints for a model that had
	// ok=15 on another rung. A refusal is the breaker WORKING on evidence it
	// already had; the question it raises is why the circuit opened, not
	// whether the rung is wired. A call that was made and failed is the model
	// or its provider.
	switch {
	case refused == attempts:
		msg += "; every attempt was refused by an open circuit — the breaker is doing its job, " +
			"so look at why the model's circuit is open (agent_model_circuits, model health history), not at the rung"
	case refused > 0 && called > 0:
		msg += fmt.Sprintf("; %d attempt(s) refused by an open circuit and %d call(s) made and failed upstream — "+
			"the model or its provider is failing, and the breaker is refusing on that evidence", refused, called)
	case called > 0:
		msg += "; calls were made and failed upstream — the model or its provider, not the rung"
	}
	return msg
}

// rungSeconds renders a duration as plain seconds ("0.4s", "41s") so the two
// populations' timings sit side by side in the same unit — the sub-second vs
// tens-of-seconds gap is what separates them in workflow-stats.
func rungSeconds(d time.Duration) string {
	return strconv.FormatFloat(math.Round(d.Seconds()*10)/10, 'f', -1, 64) + "s"
}

// formatLastFailed renders a rung's last-failed time, naming the unknown (zero)
// case rather than printing 0001-01-01T00:00:00Z as if it were a fact — a rung
// with an unknown last-failed is kept live, so it reaches the item text.
func formatLastFailed(t time.Time) string {
	if t.IsZero() {
		return "(unknown)"
	}
	return t.Format(time.RFC3339)
}

// rungPopulations renders the three populations a dead rung's attempts fall
// into, omitting the empty ones so the common single-cause rung reads as one
// clause.
func rungPopulations(r deadFallbackRung) string {
	parts := make([]string, 0, 3)
	if r.refused > 0 {
		parts = append(parts, fmt.Sprintf("%d refused by an open circuit", r.refused))
	}
	if r.calledAndFailed > 0 {
		parts = append(parts, fmt.Sprintf("%d called and failed upstream", r.calledAndFailed))
	}
	if env := r.attempts - r.refused - r.calledAndFailed; env > 0 {
		parts = append(parts, fmt.Sprintf("%d failed before any call (container or environment)", env))
	}
	return strings.Join(parts, ", ")
}

// queryDeadFallbackRungs finds fallback steps with attempts and no successes.
//
// Matched on the step id rather than a step TYPE because a fallback rung is a
// naming convention in the workflow, not a schema concept: the executor writes
// `<step>_model_fallback` and `<step>_infra_retryN` when the ladder synthesises
// a hop. Reading the convention here is honest about what it is — a heuristic
// over the ledger — and it is the only thing that distinguishes a rung from an
// ordinary step in this table.
func (h *DoctorHandlers) queryDeadFallbackRungs(ctx context.Context) ([]deadFallbackRung, error) {
	// PORTABLE BY CONSTRUCTION (doctor design, Extension 2026-09-04 E2/E2.1).
	// This query had four Postgres-only constructs and shipped with no
	// database-backed test, so on every SQLite deployment the check reported a
	// driver error as a WARNING — except for the LIKE, which reported nothing
	// at all, which was worse. Each rewrite is equivalent, not merely similar:
	//
	//   COUNT(*) FILTER (WHERE p)  →  SUM(CASE WHEN p THEN 1 ELSE 0 END)
	//       exact for integer counts.
	//   = ANY($3) + pq.Array       →  IN (…) built from the slice
	//       same set membership, no array type needed.
	//   (ARRAY_AGG(x ORDER BY t DESC))[1]  →  correlated SELECT … LIMIT 1
	//       equivalent HERE because the aggregate sits behind
	//       HAVING COUNT(*) >= $2 with $2 >= 1, so no empty group reaches the
	//       output and [1] always indexes a real element. The correlation
	//       compares COALESCE(role,'') rather than role so it reproduces
	//       GROUP BY's NULL grouping (role = NULL never matches). Ties on
	//       recorded_at are arbitrary in both forms — unchanged, not improved.
	//   LIKE '%\_model\_fallback%'  →  the same pattern + ESCAPE '\'
	//       Postgres treats \ as LIKE's default escape; SQLite has NO default
	//       escape character, so there the pattern asked for a literal
	//       backslash and matched nothing. Measured 2026-09-04: 0 rows without
	//       the clause, the right row with it. Both drivers accept ESCAPE.
	classPlaceholders := make([]string, 0, len(unreachedInferenceClasses))
	args := []any{time.Now().Add(-fallbackRungWindow), h.doctorThresholds().FallbackRungMinAttempts.Value}
	for _, c := range unreachedInferenceClasses {
		args = append(args, c)
		classPlaceholders = append(classPlaceholders, fmt.Sprintf("$%d", len(args)))
	}
	rows, err := h.db.QueryContext(ctx, `
		SELECT o.step_id,
		       COALESCE(o.role, ''),
		       COALESCE(o.model, ''),
		       COUNT(*)                                              AS attempts,
		       SUM(CASE WHEN o.outcome = 'ok' THEN 1 ELSE 0 END)     AS successes,
		       -- The two populations the verdict must tell apart (backlog
		       -- 2026-09-04): a refusal never sent a request; a failed call did.
		       SUM(CASE WHEN o.error_class = 'model_unhealthy' THEN 1 ELSE 0 END) AS refused,
		       SUM(CASE WHEN o.error_class = 'llm_call_failed' THEN 1 ELSE 0 END) AS called_and_failed,
		       COALESCE(AVG(o.duration_ms), 0)                       AS avg_duration_ms,
		       MAX(o.recorded_at)                                    AS last_at,
		       (SELECT COALESCE(i.error_class, '')
		          FROM execution_step_outcomes i
		         WHERE i.step_id = o.step_id
		           AND COALESCE(i.role, '') = COALESCE(o.role, '')
		           AND COALESCE(i.model, '') = COALESCE(o.model, '')
		           AND i.recorded_at >= $1
		         ORDER BY i.recorded_at DESC
		         LIMIT 1)                                            AS last_class
		  FROM execution_step_outcomes o
		 WHERE o.recorded_at >= $1
		   AND o.step_id LIKE '%\_model\_fallback%' ESCAPE '\'
		 GROUP BY o.step_id, o.role, o.model
		HAVING COUNT(*) >= $2
		   AND SUM(CASE WHEN o.outcome = 'ok' THEN 1 ELSE 0 END) = 0
		   -- EVERY attempt must have failed before inference. A rung with even
		   -- one judged failure demonstrably reaches the model, so it is not
		   -- dead; it is producing bad output, which is a different surface.
		   AND COUNT(*) = SUM(CASE WHEN o.error_class IN (`+strings.Join(classPlaceholders, ", ")+`) THEN 1 ELSE 0 END)
		 ORDER BY COUNT(*) DESC, o.step_id`,
		args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []deadFallbackRung
	for rows.Next() {
		var r deadFallbackRung
		var successes int
		// MAX(recorded_at) comes back as a time.Time on Postgres and as a
		// STRING on SQLite (the sqlite layer stores RFC3339Nano text), so a
		// sql.NullTime destination fails to scan there — a portability break
		// in the RESULT rather than the SQL, and the one the driver-portability
		// test caught after the query itself was fixed. `any` accepts both and
		// timestampValue normalises.
		var last any
		var lastClass sql.NullString
		// AVG over an integer column is NUMERIC on Postgres and REAL on
		// SQLite; float64 reads both.
		var avgMs float64
		if err := rows.Scan(&r.stepID, &r.role, &r.model, &r.attempts, &successes,
			&r.refused, &r.calledAndFailed, &avgMs, &last, &lastClass); err != nil {
			return nil, err
		}
		r.avgDuration = time.Duration(avgMs * float64(time.Millisecond))
		r.lastFailed = timestampValue(last)
		r.lastClass = lastClass.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// timestampValue normalises a scanned timestamp across drivers: Postgres hands
// back a time.Time, SQLite the RFC3339Nano text its repositories write. A value
// it cannot read yields the zero time, which every caller here renders as "no
// timestamp" rather than failing the check over a display field.
func timestampValue(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		return t
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, t); err == nil {
				return parsed
			}
		}
	case []byte:
		return timestampValue(string(t))
	}
	return time.Time{}
}
