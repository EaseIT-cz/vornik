package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/pricing/upstream"
	"vornik.io/vornik/internal/registry"
)

// checkPricingDrift reports prices that disagree with the PINNED upstream
// snapshot. It is the sibling `pricing_coverage` needs: coverage answers "is
// there an entry", and a present-but-stale rate is invisible to every other
// check while still driving cost metrics, budget enforcement and spend
// attribution.
//
// It decides nothing (C6). Upstream is not automatically right — the largest
// disagreement in this deployment is `deepseek-v4-flash`, where OUR number is
// the operator's vendor-supplied rate and upstream is wrong by 4.6x — so the
// finding carries both numbers and no code path writes pricing.yaml.
//
// Design https://docs.vornik.io,
// amendment 2026-09-17.
func (h *DoctorHandlers) checkPricingDrift(ctx context.Context) DoctorCheck {
	snap, err := upstream.Load()
	if err != nil {
		return DoctorCheck{
			Name:    "pricing_drift",
			Status:  "WARNING",
			Message: fmt.Sprintf("pinned upstream price snapshot unreadable: %v", err),
		}
	}
	return h.checkPricingDriftAgainst(ctx, snap)
}

// checkPricingDriftAgainst is the check against an explicit snapshot, so the
// comparison is testable without rebuilding the embedded artifact.
func (h *DoctorHandlers) checkPricingDriftAgainst(ctx context.Context, snap upstream.Snapshot) DoctorCheck {
	name := "pricing_drift"
	if h.pricingPath == "" {
		// Examined nothing. Reporting OK here is the exact failure the parent
		// design exists to remove.
		return DoctorCheck{Name: name, Status: "SKIPPED",
			Message: "pricing.yaml path not configured; no prices were compared"}
	}
	table, err := pricing.Load(h.pricingPath)
	if err != nil {
		return DoctorCheck{Name: name, Status: "ERROR",
			Message: fmt.Sprintf("load pricing table: %v", err)}
	}

	ours := upstream.RatesFrom(table)
	rep := snap.Compare(ours, upstream.DriftThreshold)
	total := len(ours)

	// C1: the denominator is what was COMPARED. "3 prices drifted" would read
	// as 3 of the whole table; it means 3 of the ids that upstream prices at
	// all. The rest are a naming-convention gap whose resolution needs to know
	// which provider serves the id — a string match would book another
	// provider's price.
	scope := fmt.Sprintf("compared %d of %d priced id(s) against %s@%s; %d could not be verified (no upstream entry)",
		rep.Compared, total, snap.Provenance.Repo, shortCommit(snap.Provenance.Commit), rep.Unmatched)

	var items []string
	used, usedErr := h.usedModels(ctx)
	shipped := h.shippedRates()
	inUse, asShipped := 0, 0
	for _, d := range rep.Drifted {
		note := "not used here"
		if usedErr != nil || used[d.ID] {
			note = "check the provider's price page; if ours is wrong, correct it in " + h.pricingPath
			if r, ok := shipped[d.ID]; ok && r.Input == d.OurInput && r.Output == d.OurOutput {
				asShipped++
				note = "the price Vornik ships, not changed here; " + note
			} else {
				inUse++
			}
		}
		items = append(items, fmt.Sprintf(
			"%s — ours in/out %.4f/%.4f, upstream %.4f/%.4f (%.0f%% apart): %s",
			d.ID, d.OurInput, d.OurOutput, d.UpstreamInput, d.UpstreamOutput, d.Ratio*100, note))
	}
	// D8: an available field is a different action from a disagreement, so it
	// is listed separately and never counted as drift.
	for _, e := range rep.CacheReadAvailable {
		items = append(items, fmt.Sprintf(
			"%s — upstream has a cache_read rate of %.4f (context %d) that this table does not carry. "+
				"Omitting the tier overstated a prompt-heavy agent workload by 2.6x on 2026-09-17",
			e.ID, e.CacheRead, e.MaxInputTokens))
	}

	if len(rep.Drifted) == 0 {
		msg := "no price disagrees with the pinned snapshot by more than 10% — " + scope
		if len(items) == 0 {
			return DoctorCheck{Name: name, Status: "OK", Message: msg}
		}
		// Enrichment alone is not a wrong price, so the check still reads OK.
		return DoctorCheck{Name: name, Status: "OK", Message: msg, Items: items}
	}
	if inUse == 0 && asShipped > 0 {
		// Vornik's own table is for Vornik to review, not a fault of this
		// install (#1825). It is still said: the cost may be wrong.
		msg := fmt.Sprintf("%d price(s) of models in use disagree with the pinned upstream snapshot, so their costs may be wrong; "+
			"each is as Vornik ships it, so it is not counted as an issue of this install (%d disagree in all) — %s",
			asShipped, len(rep.Drifted), scope)
		if usedErr != nil {
			msg = fmt.Sprintf("%d price(s) disagree with the pinned upstream snapshot, each as Vornik ships it, so none is counted as an issue of this install; "+
				"which of these models are in use is unknown (%v) — %s", len(rep.Drifted), usedErr, scope)
		}
		return DoctorCheck{Name: name, Status: "OK", Items: items, Message: msg}
	}
	if inUse == 0 {
		// A wrong price for a model nobody calls bills nothing. It is still
		// listed, and warns with the first use or reference.
		return DoctorCheck{Name: name, Status: "OK", Items: items,
			Message: fmt.Sprintf("no model this install names in its configuration or called in the last %d days has a disputed price; "+
				"%d other price(s) disagree with the pinned snapshot — %s", usedModelsDays, len(rep.Drifted), scope)}
	}
	msg := fmt.Sprintf("%d price(s) of models in use disagree with the pinned upstream snapshot, so costs and budgets may be wrong (%d disagree in all) — %s",
		inUse+asShipped, len(rep.Drifted), scope)
	if usedErr != nil {
		msg = fmt.Sprintf("%d price(s) disagree with the pinned upstream snapshot; which of these models are in use is unknown (%v) — %s",
			len(rep.Drifted), usedErr, scope)
	}
	return DoctorCheck{Name: name, Status: "WARNING", Message: msg, Items: items}
}

// shippedRates are the prices of the table this release ships, from the
// installer's baseline. Without a readable baseline it is empty, and every
// disputed price counts: nothing shows that the operator did not write it.
func (h *DoctorHandlers) shippedRates() map[string]upstream.Rate {
	table, err := pricing.Load(filepath.Join(h.configDir, ".templates", "pricing.yaml"))
	if h.configDir == "" || err != nil {
		return nil
	}
	return upstream.RatesFrom(table)
}

// usedModelsDays is how far back a call makes a model "in use".
const usedModelsDays = 30

// usedModels are the models the configuration names, and those the cost ledger
// holds: a client of the chat proxy can call a model no configuration names.
func (h *DoctorHandlers) usedModels(ctx context.Context) (map[string]bool, error) {
	if h.configDir == "" || h.db == nil {
		return nil, errors.New("no config dir or no database")
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return nil, fmt.Errorf("load the configuration: %w", err)
	}
	used := map[string]bool{}
	for model := range h.referencedModels(reg) {
		used[model] = true
	}
	rows, err := h.db.QueryContext(ctx, `SELECT DISTINCT model FROM task_llm_usage WHERE recorded_at >= $1`,
		time.Now().UTC().AddDate(0, 0, -usedModelsDays))
	if err != nil {
		return nil, fmt.Errorf("read the cost ledger: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			return nil, fmt.Errorf("read the cost ledger: %w", err)
		}
		used[model] = true
	}
	return used, rows.Err()
}

func shortCommit(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}
