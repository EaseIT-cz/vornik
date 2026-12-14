package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbridge"
	"vornik.io/vornik/internal/companionauth"
)

// `vornikctl companion login` and `vornikctl companion token` (LLD 25 F4.1 A,
// GitHub #1024): sign a machine in through the browser, with no companion
// key copied to it, and hand scripts a current access token.

var companionLoginForce bool

// companionTokenHeaderJSON makes `token` print the object Claude Code's
// headersHelper reads (LLD 25 F4.1 A, the plugin half).
var companionTokenHeaderJSON bool

var companionLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Sign this machine in to Vornik through the browser (no key to copy)",
	Long: `Sign this machine in to Vornik's companion endpoint with the OAuth device
grant: vornikctl prints an address and a short code, you open the address in
any browser, sign in and approve, and the tokens land in the key file the
bridge reads (<config dir>/vornik/companion/<name>.key, mode 0600).

The key file refreshes itself: the bridge and 'vornikctl companion token'
take a lock on it, reuse the access token while it lasts, and refresh it
otherwise. A file that holds a companion key is not replaced unless you pass
--force, since automation may depend on it.

Vornik must have companion.oauth enabled with a public_url.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runCompanionLogin(cmd.Context(), cmd.OutOrStdout())
	},
}

var companionTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Print a current companion bearer token for scripts (refreshed when needed)",
	Long: `Print what to present as the companion bearer: for a signed-in machine a
current access token (refreshed under the key file's lock when a minute or
less remains), for a key file the key itself. The token goes to stdout; treat
it as a secret.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runCompanionToken(cmd.Context(), cmd.OutOrStdout())
	},
}

func init() {
	for _, c := range []*cobra.Command{companionLoginCmd, companionTokenCmd} {
		c.Flags().StringVar(&companionDeskName, "name", "default", "The key file's name (2 to 16 lowercase letters and digits)")
	}
	companionLoginCmd.Flags().StringVar(&companionDeskURL, "url", "", "Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then "+DefaultAPIURL+")")
	companionLoginCmd.Flags().BoolVar(&companionLoginForce, "force", false, "Replace a companion key held in the key file")
	companionTokenCmd.Flags().BoolVar(&companionTokenHeaderJSON, "header-json", false, `Print {"Authorization": "Bearer <token>"}, the form Claude Code's headersHelper reads`)
	companionCmd.AddCommand(companionLoginCmd, companionTokenCmd)
}

func runCompanionLogin(ctx context.Context, out io.Writer) error {
	path, err := companionKeyFile(companionDeskName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	host, _ := os.Hostname()
	return companionauth.Login(ctx, companionauth.LoginOptions{
		URL: companionBaseURL(), Path: path, ClientName: "vornikctl on " + host, Force: companionLoginForce,
		Load: agentbridge.LoadKey, HTTP: &http.Client{Timeout: 30 * time.Second}, Out: out, Now: time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	})
}

func runCompanionToken(ctx context.Context, out io.Writer) error {
	path, err := companionKeyFile(companionDeskName)
	if err != nil {
		return err
	}
	tok, err := companionauth.Token(ctx, path, agentbridge.LoadKey, &http.Client{Timeout: 30 * time.Second}, time.Now)
	if err != nil {
		return err
	}
	if companionTokenHeaderJSON {
		return json.NewEncoder(out).Encode(map[string]string{"Authorization": "Bearer " + tok})
	}
	_, err = fmt.Fprintln(out, tok)
	return err
}
