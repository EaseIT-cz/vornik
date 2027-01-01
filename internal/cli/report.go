package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
)

var (
	reportSummary string
	reportTask    string
	reportSince   string
	reportOffline bool
	reportURLOnly bool
	reportDryRun  bool
)

var reportCmd = &cobra.Command{
	Use:   "report",
	Short: "File an anonymized problem report to EaseIT-cz/vornik (guided, zero-auth)",
	Long: `Collect anonymized diagnostics and produce a ready-to-open EaseIT-cz/vornik
GitHub issue URL you submit with your OWN account. Works with the daemon up
(rich diagnostics) or down (offline static checks — e.g. an install failure).

Nothing is posted automatically. The issue body is anonymized (secrets, emails,
paths, host names, addresses and URLs, and the names of your projects, swarms and
workflows are replaced). It cannot know every name in free text: review it before
you submit.`,
	RunE: runReport,
}

func init() {
	reportCmd.Flags().StringVar(&reportSummary, "summary", "", "one-line description of the problem (anonymized before posting)")
	reportCmd.Flags().StringVar(&reportTask, "task", "", "a task id whose support-report bundle you may attach")
	reportCmd.Flags().StringVar(&reportSince, "since", "", "a time window whose support-report bundle you may attach")
	reportCmd.Flags().BoolVar(&reportOffline, "offline", false, "force offline diagnostics (skip the daemon)")
	reportCmd.Flags().BoolVar(&reportURLOnly, "url-only", false, "print only the prefilled issue URL")
	reportCmd.Flags().BoolVar(&reportDryRun, "dry-run", false, "print the anonymized body only; submit/emit nothing else")
	rootCmd.AddCommand(reportCmd)
}

func runReport(_ *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	daemonUp, checks, configPath := collectDoctorForReport(ctx)
	names, namesErr := installationNames(resolveConfigsDir(configPath))
	if namesErr != nil {
		fmt.Fprintf(os.Stderr, "Not every project, swarm and workflow name of this installation could be read (%v).\nLook for them in the text before you submit it.\n\n", namesErr)
	}

	host, _ := os.Hostname()
	body, err := report.AnonymizeBody(report.BodyInput{
		Version:   Version,
		Edition:   edition,
		BuildDate: BuildDate,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Hostname:  host,
		DaemonUp:  daemonUp,
		Checks:    checks,
		Symptom:   reportSummary,
		Names:     names,
	})
	if err != nil {
		return err // static fail-closed message (never wraps the offending value)
	}

	issueURL := report.IssueURL(report.Title(edition, reportTitle(checks, daemonUp)), body)

	switch {
	case reportDryRun:
		fmt.Println("--- anonymized issue body (preview — nothing is submitted) ---")
		fmt.Println(body)
		return nil
	case reportURLOnly:
		fmt.Println(issueURL)
		return nil
	}

	fmt.Println("The issue body below is ANONYMIZED and will be PUBLIC on github.com/EaseIT-cz/vornik.")
	fmt.Println("Review it before you submit.")
	fmt.Println()
	fmt.Println(body)
	fmt.Println("Open this prefilled issue, review it, then submit with your GitHub account:")
	fmt.Println("  " + issueURL)
	// The bundle guidance is printed ALWAYS, not only when a scope flag was given.
	// A reporter who did not think to pass --task is exactly the one who does not
	// know the bundle exists — and a report with no logs was the complaint that
	// prompted this (operator, 2026-08-03).
	fmt.Println()
	fmt.Println(report.BundleGuidance(bundleSelector(), edition))
	return nil
}

// bundleSelector renders the support-report scope for the guidance text: the
// user's own --task/--since when they gave one, otherwise a placeholder that
// shows the shape rather than pretending we know their task.
func bundleSelector() string {
	switch {
	case reportSince != "":
		return "--since " + reportSince
	case reportTask != "":
		return "--task " + reportTask
	default:
		return "--task <task-id>   # or: --since 2h"
	}
}

// installationNames reads what the public body must not name. Each file's name
// counts even when the file does not load: a broken configuration is what many
// reports are about. The error says that a name may be missing.
func installationNames(dir string) (report.Names, error) {
	if dir == "" {
		return report.Names{}, errors.New("no configuration directory found on this machine")
	}
	files := func(sub string) ([]string, error) {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		var names []string
		for _, e := range entries {
			stem, _, _ := strings.Cut(e.Name(), ".")
			if stem != "" && !e.IsDir() && !strings.EqualFold(stem, "readme") {
				names = append(names, stem)
			}
		}
		return names, err
	}
	var n report.Names
	var errs [6]error
	n.Projects, errs[0] = files("projects")
	n.Swarms, errs[1] = files("swarms")
	n.Workflows, errs[2] = files("workflows")
	projects, err := registry.LoadProjects(dir)
	errs[3] = err
	for id, p := range projects {
		n.Projects = append(n.Projects, id, p.DisplayName)
	}
	swarms, err := registry.LoadSwarms(dir)
	errs[4] = err
	n.Swarms = slices.AppendSeq(n.Swarms, maps.Keys(swarms))
	workflows, err := registry.LoadWorkflows(dir)
	errs[5] = err
	n.Workflows = slices.AppendSeq(n.Workflows, maps.Keys(workflows))
	return n, errors.Join(errs[:]...)
}

// collectDoctorForReport returns (daemonUp, checks, the config file that the
// offline checks read). It tries the daemon's
// /doctor; on any connection error (or --offline) it falls back to the offline
// static checks — it NEVER hard-fails on a down daemon (install-time reporting
// is the whole point).
func collectDoctorForReport(ctx context.Context) (bool, []report.Check, string) {
	if !reportOffline {
		if checks, ok := onlineDoctorChecks(); ok {
			return true, checks, ""
		}
	}
	rep, configPath := buildOfflineDoctorReport(ctx)
	return false, toReportChecks(rep.Checks), configPath
}

func onlineDoctorChecks() ([]report.Check, bool) {
	client := ClientFromEnv()
	resp, err := client.Post("/api/v1/doctor", nil)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false
	}
	var rep doctorReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, false
	}
	return toReportChecks(rep.Checks), true
}

func toReportChecks(cs []doctorCheck) []report.Check {
	out := make([]report.Check, 0, len(cs))
	for _, c := range cs {
		// Items carries the journal check's actual error lines. Dropping them was the
		// "bug report without any logs" complaint (operator, 2026-08-03) — the body
		// scrubs and caps them (report.writeCheckItems), so they pass through verbatim.
		out = append(out, report.Check{Name: c.Name, Status: c.Status, Message: c.Message, Items: c.Items})
	}
	return out
}

// reportTitle builds a short issue title from fixed strings only. Check names
// normally come from daemon enums, but the wire shape is an unrestricted
// string; copying it into a public URL would bypass the body anonymizer.
func reportTitle(checks []report.Check, daemonUp bool) string {
	for _, c := range checks {
		if strings.EqualFold(c.Status, "fail") {
			return "vornik: doctor check failing"
		}
	}
	if !daemonUp {
		return "vornik problem (offline / install)"
	}
	return "vornik problem report"
}
