package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/atomicfile"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcpauth"
)

// `vornikctl config mcp-server-ensure` (GitHub #1216; control-plane hub
// design, amendment 2026-12-21, item 3): the quickstart and the updater
// register a server they run (the bundled scraper) in config.yaml's
// daemon-wide mcp.servers. It works on the file, with or without a running
// daemon, and adds an entry only when none with that name exists: an
// operator's entry is never edited. The file is replaced, not rewritten, so
// a daemon that reloads meanwhile never reads half of it (GitHub #1231). The
// config-write lock is one process's: an edit the daemon makes at the same
// moment can still be lost.

func newConfigMCPServerEnsureCmd() *cobra.Command {
	var path, name, transport, url, bearerSecret string
	var timeout int
	cmd := &cobra.Command{
		Use:   "mcp-server-ensure",
		Short: "Add a daemon-wide MCP server to config.yaml unless one with that name exists",
		Long: `Add a daemon-wide MCP server entry (mcp.servers) to config.yaml when no
entry with the same name exists. An existing entry is left exactly as it is.
The daemon reads the change at its next reload or restart. A project still
reaches the server only through its own mcp.servers subscription.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" || transport == "" || url == "" {
				return fmt.Errorf("--name, --transport and --url are required")
			}
			p := config.ResolveConfigPath(path)
			content, err := os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("read %s: %w", p, err)
			}
			out, added, err := ensureDaemonMCPServer(content, name, transport, url, bearerSecret, timeout)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			if !added {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s already names MCP server %q; left as it is\n", p, name)
				return nil
			}
			if err := atomicfile.Write(p, out); err != nil {
				return fmt.Errorf("write %s: %w", p, err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "added MCP server %q to %s\n", name, p)
			return nil
		},
	}
	cmd.Flags().StringVar(&path, "config", "", "config.yaml to edit (default: the one the daemon reads)")
	cmd.Flags().StringVar(&name, "name", "", "server name")
	cmd.Flags().StringVar(&transport, "transport", "", "transport: sse, http or stdio")
	cmd.Flags().StringVar(&url, "url", "", "server URL")
	cmd.Flags().StringVar(&bearerSecret, "bearer-secret", "", "name of the secret the daemon sends as the bearer token, for example SCRAPER_AUTH_TOKEN (the name, never the value)")
	cmd.Flags().IntVar(&timeout, "timeout-seconds", 0, "per-request timeout (0: the daemon's default)")
	return cmd
}

// ensureDaemonMCPServer returns content with an mcp.servers entry for name,
// added when none exists (added false: content unchanged). bearerSecret names
// the secret sent as the bearer token; "" sends none (GitHub #1711).
func ensureDaemonMCPServer(content []byte, name, transport, url, bearerSecret string, timeout int) ([]byte, bool, error) {
	if _, found := config.GetYAMLListItemField(content, "mcp.servers", "name", name, "name"); found {
		return content, false, nil
	}
	fields := []config.YAMLListField{{Key: "name", Value: name}, {Key: "transport", Value: transport}, {Key: "url", Value: url}}
	if timeout > 0 {
		fields = append(fields, config.YAMLListField{Key: "timeout_seconds", Value: timeout})
	}
	if bearerSecret != "" {
		auth := mcpauth.Auth{Mode: mcpauth.ModeStatic, ValueFrom: "secret://" + bearerSecret, ValuePrefix: "Bearer "}
		if err := auth.Validate(transport); err != nil {
			return nil, false, fmt.Errorf("--bearer-secret: %w", err)
		}
		fields = append(fields, config.YAMLListField{Key: "auth", Value: map[string]any{
			"mode": auth.Mode, "value_from": auth.ValueFrom, "value_prefix": auth.ValuePrefix}})
	}
	out, err := config.AppendYAMLListItem(content, "mcp.servers", fields)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func init() {
	configCmd.AddCommand(newConfigMCPServerEnsureCmd())
}
