// Package telegram: tests for NotifyBudgetBreach — the budget alert
// notification routing. Uses the rewriting-transport rig so the
// outbound telegram API calls hit a captured-stub instead of the
// real bot.
package telegram

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/budget"
)

func TestNotifyBudgetBreach_NilBot(t *testing.T) {
	var b *Bot
	// Must not panic.
	b.NotifyBudgetBreach(context.Background(), "p1", "soft", "daily", budget.Decision{})
}

func TestNotifyBudgetBreach_EmptyFields(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	// Empty projectID / level / period should each short-circuit.
	bot.NotifyBudgetBreach(context.Background(), "", "soft", "daily", budget.Decision{})
	bot.NotifyBudgetBreach(context.Background(), "p1", "", "daily", budget.Decision{})
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "", budget.Decision{})
	if len(*calls) != 0 {
		t.Errorf("expected no API calls; got %d", len(*calls))
	}
}

func TestNotifyBudgetBreach_NoRecipients(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	// AllowedUsers is empty → no recipients → no calls.
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "daily", budget.Decision{DailyUSD: 1.23})
	if len(*calls) != 0 {
		t.Errorf("expected no API calls; got %d", len(*calls))
	}
}

func TestNotifyBudgetBreach_SoftDaily(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{
		111: {Allowed: true, Projects: []string{"*"}},
	}
	d := budget.Decision{DailyUSD: 4.56, Reason: "approaching cap"}
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "daily", d)
	if len(*calls) != 1 {
		t.Fatalf("expected 1 call; got %d", len(*calls))
	}
	body := (*calls)[0].Body
	if !strings.Contains(body, "soft cap breached") {
		t.Errorf("expected soft-cap headline; got %q", body)
	}
	if !strings.Contains(body, "4.56") {
		t.Errorf("expected daily figure; got %q", body)
	}
	if !strings.Contains(body, "approaching cap") {
		t.Errorf("expected reason text; got %q", body)
	}
}

func TestNotifyBudgetBreach_HardMonthly(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{
		111: {Allowed: true, Projects: []string{"*"}},
	}
	d := budget.Decision{MonthlyUSD: 99.99, Reason: "hit ceiling"}
	bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "monthly", d)
	if len(*calls) != 1 {
		t.Fatalf("expected 1 call; got %d", len(*calls))
	}
	body := (*calls)[0].Body
	if !strings.Contains(body, "hard cap hit") {
		t.Errorf("expected hard-cap headline; got %q", body)
	}
	if !strings.Contains(body, "99.99") {
		t.Errorf("expected monthly figure; got %q", body)
	}
}

func TestNotifyBudgetBreach_Dedup(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{
		111: {Allowed: true, Projects: []string{"*"}},
	}
	d := budget.Decision{DailyUSD: 1.0}
	// First call should send; second identical call should dedup.
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "daily", d)
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "daily", d)
	if len(*calls) != 1 {
		t.Errorf("expected 1 call (deduped); got %d", len(*calls))
	}
}

func TestNotifyBudgetBreach_UnknownPeriod(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{
		111: {Allowed: true, Projects: []string{"*"}},
	}
	// "weekly" isn't in the switch — periodKey defaults to "unknown".
	// The handler still fires the send (alert is best-effort even on
	// unknown buckets).
	d := budget.Decision{DailyUSD: 1.0}
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "weekly", d)
	if len(*calls) != 1 {
		t.Errorf("expected 1 call for unknown period; got %d", len(*calls))
	}
}

// Agent-administered design §18.15 (operator, 2026-10-03): the hard-cap alert
// told the operator to "bump the cap in the project YAML" for an agent
// project, whose file the renderer owns; the route there is the agent's
// set_budget, approved on the phone.
func TestNotifyBudgetBreach_AgentProjectNamesSetBudget(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{111: {Allowed: true, Projects: []string{"*"}}}
	bot.NotifyBudgetBreach(context.Background(), "claudecode--engineering", "hard", "monthly", budget.Decision{MonthlyUSD: 1.03})
	if len(*calls) != 1 {
		t.Fatalf("expected 1 call; got %d", len(*calls))
	}
	body := (*calls)[0].Body
	if strings.Contains(body, "project YAML") {
		t.Errorf("an agent project's alert must not send the operator to the YAML: %q", body)
	}
	if !strings.Contains(body, "set_budget") {
		t.Errorf("expected the set_budget route; got %q", body)
	}
}

// GitHub #1512: a task's own budget was told as the project's: "$0.00", "new
// tasks blocked", and only for the first task of a project until a restart.
func TestNotifyBudgetBreach_ATasksOwnBudget_1512(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{111: {Allowed: true, Projects: []string{"*"}}}
	for _, id := range []string{"task_a", "task_b"} {
		bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "task",
			budget.Decision{Blocked: true, Reason: id + " parked: spent $2.10 of its $2.00 per-task budget"})
	}
	bot.NotifyBudgetBreach(context.Background(), "p1", "soft", "task", budget.Decision{SoftBreached: true, Reason: "task_c spent $1.70"})
	bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "forecast", budget.Decision{Blocked: true, Reason: "would cost $9.00"})
	if len(*calls) != 4 {
		t.Fatalf("messages = %d, want one for each task and one for the refused one", len(*calls))
	}
	for i, want := range []string{"task_a", "task_b", "task_c", "would cost"} {
		body := (*calls)[i].Body
		if !strings.Contains(body, want) {
			t.Errorf("message %d does not say %q: %s", i, want, body)
		}
		for _, wrong := range []string{"0.00\\n", "new tasks blocked", "roll over", "Spent this"} {
			if strings.Contains(body, wrong) {
				t.Errorf("message %d speaks of the project's limit (%q): %s", i, wrong, body)
			}
		}
	}
}

// GitHub #1512: the notice was marked as sent before it was sent, so one failed
// send silenced it for the day.
func TestNotifyBudgetBreach_AFailedSendIsTriedAgain_1512(t *testing.T) {
	bot, calls, cleanup := makeAutopilotBot(t)
	defer cleanup()
	bot.config.AllowedUsers = map[int64]UserAccess{111: {Allowed: true, Projects: []string{"*"}}}
	good := bot.httpClient
	bot.httpClient = &http.Client{Transport: refusingTransport1512{}}
	d := budget.Decision{DailyUSD: 5, Reason: "at the limit"}
	bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "daily", d)
	bot.httpClient = good
	bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "daily", d)
	bot.NotifyBudgetBreach(context.Background(), "p1", "hard", "daily", d)
	if len(*calls) != 1 {
		t.Fatalf("messages after the failed one = %d, want exactly 1", len(*calls))
	}
}

type refusingTransport1512 struct{}

func (refusingTransport1512) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}
