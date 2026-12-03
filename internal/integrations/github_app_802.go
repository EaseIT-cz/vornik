package integrations

// GitHub #802 (github-app-channel design, "One-click App creation"): store
// and forget the instance's GitHub App. The key file and the webhook
// secret are written before the config block that names them, so no boot
// sees a block whose credentials are missing; any failure removes what
// this call wrote.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/featuredoctor"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
)

// ErrGitHubAppExists refuses an App that is already registered (GitHub #975:
// several Apps may be registered, each once).
var ErrGitHubAppExists = errors.New("this GitHub App is already registered")

// ErrGitHubAppOtherAPI refuses an App on another GitHub API than the
// registered ones: one webhook channel serves every App and dials one API.
var ErrGitHubAppOtherAPI = errors.New("every registered GitHub App must use the same GitHub (github.com or one GitHub Enterprise server)")

// GitHubAppCredentials is the operator credential store's write side.
type GitHubAppCredentials interface {
	Put(ctx context.Context, name string, value []byte, who persistence.AdminAuditEntry) error
	Delete(ctx context.Context, name string, who persistence.AdminAuditEntry) error
}

// GitHubAppStoreDeps are the store's collaborators.
type GitHubAppStoreDeps struct {
	ConfigPath  string // the daemon's config.yaml
	SecretsDir  string // <configDir>/secrets
	Credentials GitHubAppCredentials
	Audit       interface {
		Insert(ctx context.Context, e *persistence.AdminAuditEntry) error
	}
	// Logger records an audit row that could not be written; the zero value
	// logs nothing.
	Logger zerolog.Logger
}

const githubAppKeyFile = "github-app.pem"

// publicGitHubAPI is stored as "" (the default), so a block written for
// github.com reads like one an operator would write.
const publicGitHubAPI = "https://api.github.com"

func (d GitHubAppStoreDeps) keyPath() string { return GitHubAppKeyPath(d.SecretsDir) }

// GitHubAppKeyPath is where the instance's App key lives, registered or not:
// the registry refuses any hand-made block that uses it (GitHub #812).
func GitHubAppKeyPath(secretsDir string) string { return filepath.Join(secretsDir, githubAppKeyFile) }

// RegisterGitHubApp stores app: the key (0600), the webhook secret in the
// credential store, then its config entry, validated. The first App is the
// github_app_registration block with the fixed key file and secret, as
// before; a further App (GitHub #975) is a github_app_registrations item with
// secrets/github-app-<app_id>.pem and VORNIK_GITHUB_APP_WEBHOOK_SECRET_<app_id>.
func RegisterGitHubApp(ctx context.Context, d GitHubAppStoreDeps, app *github.ManifestApp, apiBase string, who persistence.AdminAuditEntry) error {
	if d.Credentials == nil {
		return errors.New("the credential store is not available; nothing was saved")
	}
	unlock, err := featuredoctor.LockConfigFile(ctx, d.ConfigPath)
	if err != nil {
		return err
	}
	defer unlock()
	w := &featuredoctor.FileConfigWriter{Path: d.ConfigPath}
	content, err := w.Read()
	if err != nil {
		return err
	}
	if strings.TrimRight(apiBase, "/") == publicGitHubAPI {
		apiBase = ""
	}
	// A file that does not parse is refused, never read as "no App yet":
	// that would write a further App as the first (review 1257 F1).
	existing, err := readRegistrations(content)
	if err != nil {
		return fmt.Errorf("read the registered GitHub Apps: %w", err)
	}
	for _, a := range existing {
		if a.AppID == app.ID {
			return ErrGitHubAppExists
		}
		base := strings.TrimRight(a.APIBaseURL, "/")
		if base == publicGitHubAPI {
			base = "" // a hand-written entry may spell github.com out (de95 F-C)
		}
		if base != strings.TrimRight(apiBase, "/") {
			return ErrGitHubAppOtherAPI
		}
	}
	key, cred := d.keyPath(), config.GitHubAppWebhookSecretCredential
	if len(existing) > 0 {
		key = filepath.Join(d.SecretsDir, fmt.Sprintf("github-app-%d.pem", app.ID))
		cred = fmt.Sprintf("%s_%d", config.GitHubAppWebhookSecretCredential, app.ID)
	}
	if err := placeSecretFile(key, app.PEM); err != nil {
		return err
	}
	undo := func(cause error) error {
		_ = os.Remove(key)
		_ = d.Credentials.Delete(ctx, cred, who)
		return cause
	}
	if err := d.Credentials.Put(ctx, cred, []byte(app.WebhookSecret), who); err != nil {
		return undo(fmt.Errorf("store the webhook secret: %w", err))
	}
	out := content
	if len(existing) == 0 {
		for _, kv := range []struct {
			k string
			v any
		}{{"app_id", int(app.ID)}, {"slug", app.Slug}, {"owner", app.Owner}, {"html_url", app.HTMLURL}, {"api_base_url", apiBase}, {"private_key_path", key}} {
			if out, _, err = config.SetYAMLKey(out, "github_app_registration."+kv.k, kv.v); err != nil {
				return undo(err)
			}
		}
	} else {
		fields := []config.YAMLListField{{Key: "app_id", Value: int(app.ID)}, {Key: "slug", Value: app.Slug}, {Key: "owner", Value: app.Owner},
			{Key: "html_url", Value: app.HTMLURL}}
		if apiBase != "" {
			fields = append(fields, config.YAMLListField{Key: "api_base_url", Value: apiBase})
		}
		fields = append(fields, config.YAMLListField{Key: "private_key_path", Value: key},
			config.YAMLListField{Key: "webhook_secret_credential", Value: cred})
		if out, err = config.AppendYAMLListItem(out, "github_app_registrations", fields); err != nil {
			return undo(err)
		}
	}
	if err := writeValidated(d, w, out); err != nil {
		return undo(err)
	}
	audit(ctx, d, who, "github_app.create", app.Slug, map[string]any{"app_id": app.ID, "owner": app.Owner})
	return nil
}

// writeValidated writes out with a backup, and restores it when the write or
// the validation of the result fails. A restore that fails is logged: the
// file then holds the half-applied change (review 3983 F1).
func writeValidated(d GitHubAppStoreDeps, w *featuredoctor.FileConfigWriter, out []byte) error {
	backup, err := w.Backup()
	if err != nil {
		return err
	}
	restore := func(cause error) error {
		if rerr := w.Restore(backup); rerr != nil {
			d.Logger.Error().Err(rerr).Str("config", d.ConfigPath).Msg("github app: restoring the config after a failed change failed; check the file")
		}
		return cause
	}
	if err := w.Write(out); err != nil {
		return restore(err)
	}
	if err := w.Validate(); err != nil {
		return restore(err)
	}
	return nil
}

// ForgetGitHubApp removes App appID's config entry, then its key file and
// its webhook secret: the reverse of Register's order, so no boot sees an
// entry whose credentials are gone. The other Apps are untouched (GitHub
// #975). A failure after the entry is removed leaves the two unused;
// forgetting again finds no entry and is no error. A key file is removed
// only when it is in the secrets directory, where the console writes keys.
// The App itself stays on GitHub.
func ForgetGitHubApp(ctx context.Context, d GitHubAppStoreDeps, appID int64, who persistence.AdminAuditEntry) error {
	if d.Credentials == nil {
		return errors.New("the credential store is not available; the App was not forgotten")
	}
	unlock, err := featuredoctor.LockConfigFile(ctx, d.ConfigPath)
	if err != nil {
		return err
	}
	defer unlock()
	w := &featuredoctor.FileConfigWriter{Path: d.ConfigPath}
	content, err := w.Read()
	if err != nil {
		return err
	}
	var single struct {
		G config.GitHubAppRegistration `yaml:"github_app_registration"`
	}
	_ = yaml.Unmarshal(content, &single)
	apps, err := readRegistrations(content)
	if err != nil {
		return err
	}
	var target config.GitHubAppRegistration
	for _, a := range apps {
		if a.AppID == appID {
			target = a
		}
	}
	if target.AppID == 0 {
		// No entry: an earlier forget may have removed it and then failed.
		// Remove what this App would have left (review 1257 F2): its own key
		// file and credential, and the first App's fixed ones only while no
		// single block names them.
		return forgetLeftovers(ctx, d, appID, apps, who)
	}
	var out []byte
	if single.G.AppID == appID {
		out, _, err = config.DeleteYAMLKey(content, "github_app_registration")
	} else {
		out, _, err = config.RemoveYAMLListItemByField(content, "github_app_registrations", "app_id", fmt.Sprintf("%d", appID))
	}
	if err != nil {
		return err
	}
	if err := writeValidated(d, w, out); err != nil {
		return err
	}
	if key := target.PrivateKeyPath; key != "" && filepath.Dir(filepath.Clean(key)) == filepath.Clean(d.SecretsDir) {
		if err := os.Remove(key); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := d.Credentials.Delete(ctx, target.WebhookSecretCredential, who); err != nil {
		return err
	}
	audit(ctx, d, who, "github_app.forget", target.Slug, map[string]any{"app_id": appID})
	return nil
}

// forgetLeftovers removes the key file and secret credential App appID would
// have left when no config entry names the App any more: its own
// github-app-<app_id>.pem and credential, and the first App's fixed ones. A
// name any remaining entry still uses is never removed (review de95 F-A: a
// hand-written entry may reuse the fixed names).
func forgetLeftovers(ctx context.Context, d GitHubAppStoreDeps, appID int64, remaining []config.GitHubAppRegistration, who persistence.AdminAuditEntry) error {
	usedKeys, usedCreds := map[string]bool{}, map[string]bool{}
	for _, a := range remaining {
		usedKeys[filepath.Clean(a.PrivateKeyPath)] = true
		usedCreds[a.WebhookSecretCredential] = true
	}
	for _, k := range []string{filepath.Join(d.SecretsDir, fmt.Sprintf("github-app-%d.pem", appID)), d.keyPath()} {
		if usedKeys[filepath.Clean(k)] {
			continue
		}
		if err := os.Remove(k); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, c := range []string{fmt.Sprintf("%s_%d", config.GitHubAppWebhookSecretCredential, appID), config.GitHubAppWebhookSecretCredential} {
		if usedCreds[c] {
			continue
		}
		if err := d.Credentials.Delete(ctx, c, who); err != nil {
			return err
		}
	}
	audit(ctx, d, who, "github_app.forget_leftovers", fmt.Sprintf("app %d", appID), map[string]any{"app_id": appID})
	return nil
}

// readRegistrations is every App the file registers (GitHub #975), in
// config.GitHubAppsFrom's order. A file that does not parse returns the error.
func readRegistrations(content []byte) ([]config.GitHubAppRegistration, error) {
	var c struct {
		G config.GitHubAppRegistration   `yaml:"github_app_registration"`
		L []config.GitHubAppRegistration `yaml:"github_app_registrations"`
	}
	if err := yaml.Unmarshal(content, &c); err != nil {
		return nil, err
	}
	return config.GitHubAppsFrom(c.G, c.L), nil
}

// readRegistration is the first registered App, or none.
func readRegistration(content []byte) config.GitHubAppRegistration {
	if apps, _ := readRegistrations(content); len(apps) > 0 {
		return apps[0]
	}
	return config.GitHubAppRegistration{}
}

func audit(ctx context.Context, d GitHubAppStoreDeps, who persistence.AdminAuditEntry, action, target string, after map[string]any) {
	if d.Audit == nil {
		return
	}
	e := who
	e.ID = persistence.GenerateID("admaud")
	e.Action, e.Target = action, target
	if after != nil {
		b, _ := json.Marshal(after)
		e.After = string(b)
	}
	if err := d.Audit.Insert(ctx, &e); err != nil {
		// The change itself is made; say so rather than fail it.
		d.Logger.Warn().Err(err).Str("action", action).Str("target", target).Msg("github app: the admin_audit row was not written")
	}
}

// ReadGitHubAppRegistration reads the first registered App from the config
// file as it is on disk now (the console writes it while the daemon runs, so
// the loaded config is older). A read error is no registration.
func ReadGitHubAppRegistration(configPath string) config.GitHubAppRegistration {
	content, err := os.ReadFile(configPath)
	if err != nil {
		return config.GitHubAppRegistration{}
	}
	return readRegistration(content)
}

// ReadGitHubAppRegistrations reads every registered App from the config file
// as it is on disk now (GitHub #975). A read error is no registration.
func ReadGitHubAppRegistrations(configPath string) []config.GitHubAppRegistration {
	content, err := os.ReadFile(configPath)
	if err != nil {
		return nil
	}
	apps, _ := readRegistrations(content)
	return apps
}

// seenKeyPaths is every key path a config file has named since boot, by
// config path. The guards keep protecting them: a file that does not parse,
// or parses with entries missing (a write in progress), never narrows the
// guard (reviews c992 F1, 7582 F1). A forgotten App's path stays in the set;
// protecting a key that is gone refuses nothing.
var seenKeyPaths sync.Map // configPath -> map[string]bool

// GitHubAppKeyPaths is every instance App key path the #812 and #820 guards
// protect (GitHub #975). It returns three kinds of path: the fixed
// secrets/github-app.pem path, registered or not; every github-app*.pem file
// in the secrets directory, where the console writes each App's key; and
// every key path the config file has named since boot.
func GitHubAppKeyPaths(configPath, secretsDir string) []string {
	out := []string{GitHubAppKeyPath(secretsDir)}
	if files, err := filepath.Glob(filepath.Join(secretsDir, "github-app*.pem")); err == nil {
		out = append(out, files...)
	}
	seen := map[string]bool{}
	if prev, ok := seenKeyPaths.Load(configPath); ok {
		for p := range prev.(map[string]bool) {
			seen[p] = true
		}
	}
	if content, err := os.ReadFile(configPath); err == nil {
		if apps, err := readRegistrations(content); err == nil {
			for _, a := range apps {
				if a.PrivateKeyPath != "" {
					seen[a.PrivateKeyPath] = true
				}
			}
		}
	}
	seenKeyPaths.Store(configPath, seen)
	for p := range seen {
		out = append(out, p)
	}
	return out
}
