package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// instinct demote: the operator's explicit demotion of a lesson shape
// (GitHub #1062 B; instinct layer design, amendment 2026-12-09).

var (
	instinctDemoteShape   string
	instinctDemoteProject string
	instinctDemoteDryRun  bool
	instinctDemoteJSON    bool

	instinctDemoteCmd = &cobra.Command{
		Use:   "demote --shape retry-resolved",
		Short: "Demote every active lesson of one shape to candidate",
		Long: `Set every active or promoted instinct of one shape to candidate.

The one shape is retry-resolved: "retrying the step resolved the <class>
failure". Such a lesson's cases are exactly the retries of its class, so its
success rate is the plain retry rate and it carries no lesson. New ones are
never promoted; this command demotes the ones already active, which feed the
failure playbooks, the architect's recovery priors and auto-apply. Each
demotion writes an admin audit row. --dry-run lists without changing.
Needs an admin key.`,
		Args: cobra.NoArgs,
		RunE: runInstinctDemote,
	}
)

func init() {
	instinctDemoteCmd.Flags().StringVar(&instinctDemoteShape, "shape", "", "Lesson shape to demote (retry-resolved)")
	instinctDemoteCmd.Flags().StringVar(&instinctDemoteProject, "project", "", "Only this project's instincts")
	instinctDemoteCmd.Flags().BoolVar(&instinctDemoteDryRun, "dry-run", false, "List what would be demoted; change nothing")
	instinctDemoteCmd.Flags().BoolVar(&instinctDemoteJSON, "json", false, "Output JSON instead of a table")
	instinctCmd.AddCommand(instinctDemoteCmd)
}

type instinctDemoteWire struct {
	Shape     string          `json:"shape"`
	DryRun    bool            `json:"dry_run"`
	Instincts []instinctEntry `json:"instincts"`
}

func runInstinctDemote(_ *cobra.Command, _ []string) error {
	if instinctDemoteShape != "retry-resolved" {
		return fmt.Errorf("instinct demote: --shape must be retry-resolved")
	}
	body := map[string]any{"shape": instinctDemoteShape, "dry_run": instinctDemoteDryRun}
	if instinctDemoteProject != "" {
		body["project_id"] = instinctDemoteProject
	}
	resp, err := ClientFromEnv().Post("/api/v1/admin/instincts/demote", body)
	if err != nil {
		return fmt.Errorf("instinct demote: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return ParseAPIError(resp)
	}
	var out instinctDemoteWire
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("instinct demote: decode failed: %w", err)
	}
	if instinctDemoteJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	verb := "Demoted"
	if out.DryRun {
		verb = "Would demote"
	}
	fmt.Printf("%s %d %s instinct(s) to candidate.\n", verb, len(out.Instincts), out.Shape)
	for _, e := range out.Instincts {
		fmt.Printf("  %s  %-9s %-12s %s\n", e.ID, e.Status, e.ProjectID, e.Action)
	}
	return nil
}
