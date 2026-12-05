package cli

// GitHub #673 slice 4b1 (LLD 25 F2.8): vornikctl companion oauth list and
// revoke, over GET /api/v1/companion/oauth/grants and POST
// /api/v1/companion/oauth/revoke. With an operator's key every companion key
// of the project is listed; with a companion key, only that key's grants.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

var (
	companionOAuthProject string
	companionOAuthKey     string
	companionOAuthClient  string
	companionOAuthJSON    bool
)

type companionOAuthGrant struct {
	ClientID   string     `json:"client_id"`
	ClientName string     `json:"client_name"`
	KeyID      string     `json:"key_id"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyLabel   string     `json:"key_label"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

var companionOAuthCmd = &cobra.Command{
	Use:   "oauth",
	Short: "List and revoke the apps connected to a project's companion keys over OAuth",
}

var companionOAuthListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the OAuth-connected apps of a project's companion keys",
	Long: `List each app connected over OAuth to a companion key of the project: the
app's client id and the name it gave itself, the key's prefix and label, and
the app's last use. No token is shown. With a companion key, only that key's
apps are listed.`,
	RunE: runCompanionOAuthList,
}

var companionOAuthRevokeCmd = &cobra.Command{
	Use:   "revoke",
	Short: "Disconnect one app from one companion key, keeping the key",
	Long: `Revoke every token one OAuth-connected app holds for one companion key.
The key and its other apps keep working; revoke the key itself to end every
app's access.`,
	RunE: runCompanionOAuthRevoke,
}

func init() {
	for _, c := range []*cobra.Command{companionOAuthListCmd, companionOAuthRevokeCmd} {
		c.Flags().StringVarP(&companionOAuthProject, "project", "p", "", "Project ID (required)")
		_ = c.MarkFlagRequired("project")
	}
	companionOAuthListCmd.Flags().StringVar(&companionOAuthKey, "key", "", "Only this companion key: its id, or a prefix that matches one key")
	companionOAuthListCmd.Flags().BoolVar(&companionOAuthJSON, "json", false, "Emit JSON instead of a table")
	companionOAuthRevokeCmd.Flags().StringVar(&companionOAuthKey, "key", "", "The companion key: its id, or a prefix that matches one key (required)")
	companionOAuthRevokeCmd.Flags().StringVar(&companionOAuthClient, "client", "", "The app's client id, as list shows it (required)")
	_ = companionOAuthRevokeCmd.MarkFlagRequired("key")
	_ = companionOAuthRevokeCmd.MarkFlagRequired("client")
	companionOAuthCmd.AddCommand(companionOAuthListCmd, companionOAuthRevokeCmd)
	companionCmd.AddCommand(companionOAuthCmd)
}

func fetchCompanionOAuthGrants(project, key string) ([]companionOAuthGrant, error) {
	q := url.Values{"project": {project}}
	if key != "" {
		q.Set("key", key)
	}
	resp, err := ClientFromEnv().Get("/api/v1/companion/oauth/grants?" + q.Encode())
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ParseAPIError(resp)
	}
	var out struct {
		Grants []companionOAuthGrant `json:"grants"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out.Grants, nil
}

func runCompanionOAuthList(cmd *cobra.Command, _ []string) error {
	grants, err := fetchCompanionOAuthGrants(companionOAuthProject, companionOAuthKey)
	if err != nil {
		return err
	}
	if companionOAuthJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"grants": grants})
	}
	if len(grants) == 0 {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "No app is connected over OAuth to a companion key of project %q.\n", companionOAuthProject)
		return nil
	}
	tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CLIENT\tAPP\tKEY\tLABEL\tLAST USE")
	for _, g := range grants {
		last := "never"
		if g.LastUsedAt != nil {
			last = g.LastUsedAt.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", g.ClientID, g.ClientName, g.KeyPrefix, g.KeyLabel, last)
	}
	return tw.Flush()
}

func runCompanionOAuthRevoke(cmd *cobra.Command, _ []string) error {
	grants, err := fetchCompanionOAuthGrants(companionOAuthProject, companionOAuthKey)
	if err != nil {
		return err
	}
	keyID := ""
	for _, g := range grants {
		if g.ClientID == companionOAuthClient {
			keyID = g.KeyID
		}
	}
	if keyID == "" {
		return fmt.Errorf("no app %q is connected to that key; vornikctl companion oauth list -p %s shows what is", companionOAuthClient, companionOAuthProject)
	}
	resp, err := ClientFromEnv().Post("/api/v1/companion/oauth/revoke",
		map[string]string{"project": companionOAuthProject, "key_id": keyID, "client_id": companionOAuthClient})
	if err != nil {
		return fmt.Errorf("revoke: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ParseAPIError(resp)
	}
	var out struct {
		Revoked bool `json:"revoked"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if !out.Revoked {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Nothing was live for that app and key; nothing changed.")
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Disconnected %s from the key; the key and its other apps keep working.\n", companionOAuthClient)
	return nil
}
