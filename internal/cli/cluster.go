package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// clusterNodeCLI mirrors the JSON shape for one node in GET /api/v1/cluster.
type clusterNodeCLI struct {
	InstanceID string `json:"instance_id"`
	Profile    string `json:"profile"`
	Version    string `json:"version"`
	Address    string `json:"address"`
	LastSeen   string `json:"last_seen"`
	Stale      bool   `json:"stale"`
}

// clusterLeaseCLI mirrors the JSON shape for one lease entry in GET /api/v1/cluster.
type clusterLeaseCLI struct {
	WorkerID      string `json:"worker_id"`
	HolderID      string `json:"holder_id"`
	ExpiresAt     string `json:"expires_at"`
	HolderProfile string `json:"holder_profile"`
}

// clusterStatusResponseCLI mirrors the full JSON body returned by GET /api/v1/cluster.
type clusterStatusResponseCLI struct {
	Nodes       []clusterNodeCLI  `json:"nodes"`
	Leases      []clusterLeaseCLI `json:"leases"`
	VersionSkew bool              `json:"version_skew"`
}

var clusterStatusJSON bool

var clusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Inspect the nodes of a cluster (Enterprise Edition)",
}

var clusterStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show fleet nodes, singleton-lease ownership and version skew",
	RunE:  runClusterStatus,
}

// Until 2027.1.0 the command was in internal/enterprise/cli, which no program
// imported, so no vornikctl had it (GitHub #1567).
func init() {
	clusterStatusCmd.Flags().BoolVar(&clusterStatusJSON, "json", false, "Output raw JSON response")
	clusterCmd.AddCommand(clusterStatusCmd)
	rootCmd.AddCommand(clusterCmd)
}

func runClusterStatus(cmd *cobra.Command, args []string) error {
	client := ClientFromEnv()

	resp, err := client.Get("/api/v1/cluster")
	if err != nil {
		return fmt.Errorf("failed to connect to vornik: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusNotFound:
		// The daemon hides the route from a project's key (404) and refuses
		// other keys (403); GitHub #1549.
		return fmt.Errorf("cluster status needs an Enterprise daemon with clustering.enabled: true, and an operator's key: one listed in admin.allowed_keys (%w)", ParseAPIError(resp))
	default:
		return ParseAPIError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	var report clusterStatusResponseCLI
	if err := json.Unmarshal(body, &report); err != nil {
		return fmt.Errorf("failed to parse response: %w", err)
	}

	if clusterStatusJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	return renderClusterStatus(report)
}

func renderClusterStatus(report clusterStatusResponseCLI) error {
	// --- Nodes table ---
	if len(report.Nodes) == 0 {
		fmt.Println("(no nodes registered)")
	} else {
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "INSTANCE\tPROFILE\tVERSION\tADDRESS\tLAST-SEEN\tSTALE")
		for _, n := range report.Nodes {
			stale := "no"
			if n.Stale {
				stale = "yes"
			}
			lastSeen := n.LastSeen
			if lastSeen == "" {
				lastSeen = "-"
			}
			addr := n.Address
			if addr == "" {
				addr = "-"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				n.InstanceID, n.Profile, n.Version, addr, lastSeen, stale)
		}
		_ = tw.Flush()
	}

	// --- Leases table ---
	if len(report.Leases) > 0 {
		fmt.Println()
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "WORKER\tHOLDER\tPROFILE\tEXPIRES")
		for _, l := range report.Leases {
			expires := l.ExpiresAt
			if expires == "" {
				expires = "-"
			}
			profile := l.HolderProfile
			if profile == "" {
				profile = "-"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
				l.WorkerID, l.HolderID, profile, expires)
		}
		_ = tw.Flush()
	}

	// --- Version skew warning ---
	if report.VersionSkew {
		fmt.Println()
		fmt.Println("⚠ version skew detected across the fleet")
	}

	return nil
}
