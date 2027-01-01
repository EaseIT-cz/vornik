package architecture

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// secretEnvRead matches a read of a variable whose name is not written out:
// os.Getenv(p.IMAPPasswordEnv), os.LookupEnv(key), and os.Getenv handed on as a
// function. Until 2026-12-28 it knew only names ending in "Env", so
// `envName := p.BotTokenEnv; os.Getenv(envName)` passed, and Vornik did not
// start after import-env had moved the Slack bot token into the store.
var secretEnvRead = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\b(?:\(\s*([^")]+?)\s*\)|[^(])`)

var comment = regexp.MustCompile(`(?m)//.*$`)

// operatingSettingReads are the reads by a variable name that read an
// operating setting, not a secret (agent-administered Vornik design,
// amendment 2026-11-12 E, as built at 91a5d8087). Each is "file: argument".
var operatingSettingReads = map[string]bool{
	"internal/cli/account_keys.go: claimSecretEnv":              true, // a CLI's own input, read by vornikctl
	"internal/cli/profile.go: profileAPIKeyEnv":                 true, // a CLI's own input, read by vornikctl
	"internal/config/env_overrides.go: o.Env":                   true, // the VORNIK_* override table
	"internal/executor/call_project.go: interProjectEnabledEnv": true,
	"internal/imagemanifest/provenance.go: ObtainedPathEnv":     true,
	"internal/membench/guard.go: DenyDatabasesEnv":              true,

	// Listed since 2026-12-28, when the test began to see every name that is
	// not written out.
	"cmd/mcp-bridge/main.go: envAPIKey":                                  true, // the program in the agent's container: it has no store
	"cmd/mcp-bridge/main.go: envAPIURL":                                  true,
	"cmd/mcp-bridge/main.go: envLLMAPIKey":                               true,
	"cmd/mcp-bridge/main.go: envProjectID":                               true,
	"cmd/vornik-broker/main.go: key":                                     true, // another program, with its own environment
	"internal/api/doctor_credentials_env.go: e.Key":                      true, // compares the environment with the env file
	"internal/chat/proxy_env.go: k":                                      true, // HTTP_PROXY and its kind
	"internal/cli/agent_connect.go: (as a function)":                     true, // a CLI's own input
	"internal/cli/profile.go: env":                                       true, // a CLI's own input
	"internal/config/credentials.go: name":                               true, // config.yaml's resolver: the environment, then the store
	"internal/config/secrets_env.go: k":                                  true, // the env file loader
	"internal/config/secrets_env.go: name":                               true, // the database's names, which open the store
	"internal/dispatcher/tool_set_reminder.go: maxTaskPerOperatorEnvVar": true,
	"internal/executor/livepubsub/publisher.go: name":                    true,
	"internal/mcp/client.go: key":                                        true, // PATH, HOME and their kind
	"internal/mcp/client.go: name":                                       true, // an MCP program's env map gets no stored secret: auth.mode env does
	"internal/mcpauth/inject.go: name":                                   true, // the store's own first source
	"internal/persistence/postgres/integration_helpers.go: key":          true, // the integration tests' database
	"internal/reminders/runner.go: firingGraceEnvVar":                    true,
	"internal/reminders/runner.go: legacyFiringGraceEnvVar":              true,
	"internal/reminders/runner.go: taskTypeEnvVar":                       true,
	"internal/secretstore/process.go: name":                              true, // Value itself, before the daemon's source is set
	"internal/service/container_memory_firewall.go: key":                 true, // VORNIK_MEMORY_FIREWALL_MODE
	"internal/service/stored_credentials.go: n":                          true, // asks which names the environment leaves empty
	"internal/svcunit/svcunit.go: (as a function)":                       true, // what systemd sets
	"internal/testutil/testenv/testenv.go: k":                            true, // tests
	"internal/ui/model_provider_794.go: (as a function)":                 true, // asks whether the environment overrides a stored key
}

// TestSecretReadersGoThroughTheStore_626 pins the secret reader list (GitHub
// #626 E): a secret read by its variable name goes through
// secretstore.Value (the environment, then the operator credential store),
// so a value stored in the console reaches it. A new one in
// non-test code fails here unless it is added above as an operating setting,
// with its reason. It examines every non-test .go file under internal/ and
// cmd/ and reports how many it read.
func TestSecretReadersGoThroughTheStore_626(t *testing.T) {
	root := moduleRoot(t)
	var bad []string
	examined, found := 0, 0
	seen := map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if repowalk.SkipDir(base, path, d.Name(), "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			examined++
			rel, _ := filepath.Rel(root, path)
			for _, m := range secretEnvRead.FindAllStringSubmatch(comment.ReplaceAllString(string(b), ""), -1) {
				if m[1] == "" {
					m[1] = "(as a function)"
				}
				found++
				key := filepath.ToSlash(rel) + ": " + m[1]
				seen[key] = true
				if !operatingSettingReads[key] {
					bad = append(bad, key)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("examined %d non-test Go files; %d reads by a variable name, %d allowed as operating settings", examined, found, len(operatingSettingReads))
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s reads a secret from the environment only; use secretstore.Value (or, for an operating setting, list it in operatingSettingReads with its reason)", b)
	}
	for key := range operatingSettingReads {
		file, _, _ := strings.Cut(key, ": ")
		if _, err := os.Stat(filepath.Join(root, file)); os.IsNotExist(err) {
			continue // the Community source has no broker, for one
		}
		if !seen[key] {
			t.Errorf("operatingSettingReads lists %q, which no longer exists; remove it", key)
		}
	}
	if examined < 100 {
		t.Fatalf("examined only %d files: the walk did not reach the tree", examined)
	}
}
