package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
)

// healthBudget bounds /health, as the HTTP doctor's 30 s.
const healthBudget = 30 * time.Second

// wireTelegramHealth gives the bot what /health answers (GitHub #240;
// telegram-task-control-cluster design, "Amendment 2026-12-25 (#240)").
func (c *Container) wireTelegramHealth(server *api.Server) {
	if c.TelegramBot == nil {
		return
	}
	c.TelegramBot.SetHealthReport(func(ctx context.Context) string {
		ctx, cancel := context.WithTimeout(ctx, healthBudget)
		defer cancel()
		quick, done := context.WithTimeout(ctx, 3*time.Second) // as /readyz
		ready := server.RunReadiness(quick)
		done()
		var checks []api.DoctorCheck
		if c.doctorHandlers != nil {
			checks = c.doctorHandlers.Report(ctx).Checks
		}
		return healthText(ready, checks, c.Config.Telegram.WebUIBaseURL)
	})
}

// readinessWords names what /readyz checks.
var readinessWords = map[string]string{
	"database":            "database",
	"scheduler_heartbeat": "task scheduler",
	"chat_provider":       "AI model of the chat",
	"retention_sweeper":   "clean-up of old data",
	"relay_upstream":      "connection to the relay",
}

// healthText is the answer. It is made of fixed words and counts: a check's
// name, message and items can name hosts, paths, projects or weak keys, and
// the text passes through Telegram's servers.
func healthText(ready []api.ReadinessResult, checks []api.DoctorCheck, console string) string {
	var works, broken []string
	for _, r := range ready {
		word := readinessWords[r.Name]
		if word == "" {
			word = "another part"
		}
		if r.Status == "ok" {
			works = append(works, word)
		} else {
			broken = append(broken, word)
		}
	}
	errs, warnings := map[string]int{}, map[string]int{}
	var fine, skipped, problems, notes int
	for _, c := range checks {
		switch c.Status {
		case "OK":
			fine++
		case "SKIPPED":
			skipped++
		case "WARNING":
			notes++
			warnings[api.DoctorArea(c.Name)]++
		default:
			problems++
			errs[api.DoctorArea(c.Name)]++
		}
	}

	var b strings.Builder
	switch {
	case len(broken) > 0:
		b.WriteString("🔴 Vornik has a fault and needs a person now.")
	case problems > 0:
		b.WriteString("🟠 Vornik is running, and something needs a person.")
	case len(works)+len(checks) == 0:
		b.WriteString("Nothing could be checked.")
	default:
		b.WriteString("🟢 Vornik is running. Nothing needs a person now.")
	}
	if len(broken) > 0 {
		b.WriteString("\n\nDoes not work: " + strings.Join(broken, ", "))
	}
	if len(works) > 0 {
		b.WriteString("\n\nWorks: " + strings.Join(works, ", "))
	}
	writeAreas(&b, "Needs a person", errs)
	writeAreas(&b, "Worth a look, not urgent", warnings)
	if len(checks) == 0 {
		b.WriteString("\n\nThe detailed checks are not available here.")
	} else {
		fmt.Fprintf(&b, "\n\nDetailed checks: %d. Fine: %d, problems: %d, worth a look: %d, not examined here: %d.",
			len(checks), fine, problems, notes, skipped)
	}
	if problems+notes+len(broken) > 0 {
		b.WriteString("\nDetails: ")
		if base := strings.TrimRight(console, "/"); base != "" {
			b.WriteString("the console's home page, " + base + "/ui/, names the problems; ")
		}
		b.WriteString("vornikctl doctor on the server explains each finding.")
	}
	return b.String()
}

func writeAreas(b *strings.Builder, title string, areas map[string]int) {
	if len(areas) == 0 {
		return
	}
	names := make([]string, 0, len(areas))
	for name := range areas {
		names = append(names, name)
	}
	slices.Sort(names)
	b.WriteString("\n\n" + title + ":")
	for _, name := range names {
		fmt.Fprintf(b, "\n• %s: %d", name, areas[name])
	}
}
