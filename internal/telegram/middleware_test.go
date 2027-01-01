// Coverage for the telegram middleware: user access list,
// per-user rate limiting, and the runtime-mutation hooks the
// daemon's signal handlers call (AddAllowedUser, ClearRateLimits,
// etc). Pure data-structure manipulation — no network, no DB.

package telegram

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
)

// newBareTestBot builds a Bot with no chat client wiring beyond
// what NewBot strictly requires. Used by middleware tests that
// only exercise in-memory state.
func newBareTestBot(t *testing.T, cfg BotConfig) *Bot {
	t.Helper()
	// Dev-mode by default for fixtures that configure no allowlist. Since
	// 2026-08-05 an empty AllowedUsers DENIES, and the great majority of these
	// tests are about routing, sessions, callbacks or artifacts rather than
	// authorization — they would all fail at the gate for reasons unrelated to
	// what they assert. A test that IS about the gate sets AllowedUsers (which
	// takes precedence) or clears this explicitly.
	if len(cfg.AllowedUsers) == 0 {
		cfg.AllowUnlistedUsers = true
	}
	return newGatedTestBot(t, cfg)
}

// newGatedTestBot builds a Bot from cfg VERBATIM — no dev-mode default. Use it
// for tests about the authorization gate itself, where an injected
// AllowUnlistedUsers would defeat the assertion.
func newGatedTestBot(t *testing.T, cfg BotConfig) *Bot {
	t.Helper()
	chatClient := chat.NewClient("https://api.example.com", "test-key", "gpt-4")
	bot, err := NewBot(cfg, chatClient)
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	return bot
}

// TestAllowedProjectsForUser: "every project" is said with a "*"; an empty list
// is none (GitHub #1412). Before, nil was "every project".
func TestAllowedProjectsForUser(t *testing.T) {
	users := map[int64]UserAccess{
		1: {Allowed: true, Projects: []string{"*"}},
		2: {Allowed: true, Projects: []string{"alpha"}},
		3: {Allowed: true, Projects: []string{}},
		4: {Allowed: false, Projects: []string{"*"}},
	}
	for name, tc := range map[string]struct {
		cfg  BotConfig
		user int64
		want []string
	}{
		"every project":            {BotConfig{AllowedUsers: users}, 1, []string{"*"}},
		"one project":              {BotConfig{AllowedUsers: users}, 2, []string{"alpha"}},
		"may only chat":            {BotConfig{AllowedUsers: users}, 3, nil},
		"denied":                   {BotConfig{AllowedUsers: users}, 4, nil},
		"not in the list":          {BotConfig{AllowedUsers: users}, 99, nil},
		"no list, open to all":     {BotConfig{AllowUnlistedUsers: true}, 42, []string{"*"}},
		"no list, not open to all": {BotConfig{}, 42, nil},
	} {
		tc.cfg.Token = "t"
		if got := newGatedTestBot(t, tc.cfg).AllowedProjectsForUser(tc.user); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// TestNoProject1412_ACommandSaysWhy: a person whose entry is an empty list may
// chat; /start and /project answer with one sentence instead of a picker with
// every project's name (GitHub #1412).
func TestNoProject1412_ACommandSaysWhy(t *testing.T) {
	bot := newGatedTestBot(t, BotConfig{Token: "t", AllowedUsers: map[int64]UserAccess{7: {Allowed: true, Projects: []string{}}}})
	bot.registry = oneProjectRegistry(t)
	for name, got := range map[string]string{
		"/start":   handleStart(t.Context(), bot, 7, 7),
		"/project": handleProject(t.Context(), bot, 7, 7),
	} {
		if got != NoProjectText {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestAllowedProjectsForUser_ScopedReturnsCopy — a scoped user
// gets a defensive copy of their project list so the caller
// can't mutate the bot's config.
func TestAllowedProjectsForUser_ScopedReturnsCopy(t *testing.T) {
	original := []string{"alpha", "beta"}
	bot := newBareTestBot(t, BotConfig{
		Token: "t",
		AllowedUsers: map[int64]UserAccess{
			42: {Allowed: true, Projects: original},
		},
	})
	got := bot.AllowedProjectsForUser(42)
	if len(got) != 2 {
		t.Fatalf("scoped user: got %d projects, want 2", len(got))
	}
	got[0] = "MUTATED"
	if original[0] != "alpha" {
		t.Errorf("returned slice must be a copy; caller mutation leaked: %v", original)
	}
}

// TestCheckRateLimit_Disabled covers the "no limit configured"
// path. When RateLimit <= 0, every check passes.
func TestCheckRateLimit_Disabled(t *testing.T) {
	bot := newBareTestBot(t, BotConfig{Token: "t", RateLimit: 0})
	for i := 0; i < 1000; i++ {
		if !bot.CheckRateLimit(42) {
			t.Fatalf("disabled rate limit blocked iteration %d", i)
		}
	}
}

// TestCheckRateLimit_BlocksAfterLimit walks the counter past the
// limit and verifies the gate flips closed at the right
// iteration. Each successful check increments the counter; the
// (N+1)th call within the window returns false.
func TestCheckRateLimit_BlocksAfterLimit(t *testing.T) {
	bot := newBareTestBot(t, BotConfig{Token: "t", RateLimit: 3})
	for i := 0; i < 3; i++ {
		if !bot.CheckRateLimit(42) {
			t.Errorf("call %d should pass under limit 3", i)
		}
	}
	if bot.CheckRateLimit(42) {
		t.Error("4th call must be blocked under limit 3")
	}
}

// TestGetRateLimitStatus covers the three branches:
//   - rate limiting disabled
//   - user not yet seen (returns count=0, full window left)
//   - user under limit (returns current count + remaining)
func TestGetRateLimitStatus(t *testing.T) {
	disabled := newBareTestBot(t, BotConfig{Token: "t", RateLimit: 0})
	count, reset, limited := disabled.GetRateLimitStatus(42)
	if count != 0 || reset != 0 || limited {
		t.Errorf("disabled: got count=%d reset=%v limited=%v, want 0/0/false", count, reset, limited)
	}

	bot := newBareTestBot(t, BotConfig{Token: "t", RateLimit: 5})
	count, reset, limited = bot.GetRateLimitStatus(42)
	if count != 0 || reset != time.Minute || limited {
		t.Errorf("unseen user: got count=%d reset=%v limited=%v, want 0/1m/false", count, reset, limited)
	}

	_ = bot.CheckRateLimit(42)
	_ = bot.CheckRateLimit(42)
	count, reset, limited = bot.GetRateLimitStatus(42)
	if count != 2 {
		t.Errorf("after 2 calls: got count=%d, want 2", count)
	}
	if reset <= 0 || reset > time.Minute {
		t.Errorf("after 2 calls: reset=%v, want >0 and <=1m", reset)
	}
	if limited {
		t.Error("after 2/5 calls: must not be limited yet")
	}
}

// TestClearRateLimits — operator hook for "clear all rate
// limits" via signal handler. After clearing, a previously
// limited user is fresh.
func TestClearRateLimits(t *testing.T) {
	bot := newBareTestBot(t, BotConfig{Token: "t", RateLimit: 1})
	bot.CheckRateLimit(42) // count=1
	if bot.CheckRateLimit(42) {
		t.Fatal("precondition: 42 should be limited")
	}
	bot.ClearRateLimits()
	if !bot.CheckRateLimit(42) {
		t.Error("after ClearRateLimits, 42 should pass again")
	}
}

// TestAddAllowedUser_AndGetAllowedUsers covers the operator
// hooks for runtime allowlist mutation.
func TestAddAllowedUser_AndGetAllowedUsers(t *testing.T) {
	bot := newBareTestBot(t, BotConfig{Token: "t"})
	if got := bot.GetAllowedUsers(); len(got) != 0 {
		t.Errorf("initial: got %v users, want empty", got)
	}
	bot.AddAllowedUser(101)
	bot.AddAllowedUser(202)
	got := bot.GetAllowedUsers()
	if len(got) != 2 {
		t.Errorf("after adding 2: got %d, want 2 (list=%v)", len(got), got)
	}
}

// TestRemoveAllowedUser deletes a user from the allowlist and
// verifies the change.
func TestRemoveAllowedUser(t *testing.T) {
	bot := newBareTestBot(t, BotConfig{Token: "t"})
	bot.AddAllowedUser(42)
	bot.RemoveAllowedUser(42)
	if got := bot.GetAllowedUsers(); len(got) != 0 {
		t.Errorf("after remove: got %v, want empty", got)
	}
}

// TestUserAccessHelpers covers UserAccess.Wildcard +
// CanAccessProject across the three shapes. These are pure
// methods on a small struct; locking them down so the matrix
// stays stable.
func TestUserAccessHelpers(t *testing.T) {
	tests := []struct {
		name      string
		ua        UserAccess
		project   string
		wantWild  bool
		wantAllow bool
	}{
		{
			"wildcard allowed",
			UserAccess{Allowed: true, Projects: []string{"*"}},
			"any-project",
			true, true,
		},
		{
			"scoped match",
			UserAccess{Allowed: true, Projects: []string{"alpha", "beta"}},
			"beta",
			false, true,
		},
		{
			"scoped miss",
			UserAccess{Allowed: true, Projects: []string{"alpha"}},
			"gamma",
			false, false,
		},
		{
			"denied user even with projects",
			UserAccess{Allowed: false, Projects: []string{"alpha"}},
			"alpha",
			false, false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ua.Wildcard(); got != tc.wantWild {
				t.Errorf("Wildcard: got %v, want %v", got, tc.wantWild)
			}
			if got := tc.ua.CanAccessProject(tc.project); got != tc.wantAllow {
				t.Errorf("CanAccessProject(%q): got %v, want %v", tc.project, got, tc.wantAllow)
			}
		})
	}
}
