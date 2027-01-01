package registry

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWarnWeakGitLabSetup1174(t *testing.T) {
	src := func(verify, secret, env string) ProjectWebhooks {
		return ProjectWebhooks{Sources: []ProjectWebhookSource{{Name: "gl", Verify: verify, Secret: secret, SecretEnv: env}}}
	}
	plain := &Project{ID: "a-clear"}
	plain.Forge.GitLab.BaseURL = "HTTP://gitlab.example.org"
	tls := &Project{ID: "b-tls"}
	tls.Forge.GitLab.BaseURL = "https://gitlab.example.org"
	bad := &Project{ID: "c-bad", Webhooks: src(WebhookVerifyStandardWebhooks, "", "BAD")}
	unset := &Project{ID: "d-unset", Webhooks: src(WebhookVerifyStandardWebhooks, "", "UNSET")}
	good := &Project{ID: "e-good", Webhooks: src(WebhookVerifyStandardWebhooks, "", "GOOD")}
	hmac := &Project{ID: "f-hmac", Webhooks: src("", "", "BAD")}
	env := map[string]string{"BAD": "hunter2-not-a-token", "GOOD": "whsec_c2VjcmV0"}

	var buf bytes.Buffer
	WarnWeakGitLabSetup(zerolog.New(&buf), []*Project{hmac, good, unset, bad, tls, plain, nil}, func(k string) string { return env[k] })
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 3, buf.String())
	assert.Contains(t, lines[0], `"project":"a-clear"`)
	assert.Contains(t, lines[1], `"project":"c-bad"`)
	assert.Contains(t, lines[2], `"project":"d-unset"`)
	assert.NotContains(t, buf.String(), "hunter2", "no value is logged")
}
