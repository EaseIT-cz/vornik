package service

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

type opCreds1455 struct{ calls []string }

func (f *opCreds1455) List(context.Context) (api.OperatorCredentialList, error) {
	f.calls = append(f.calls, "list")
	return api.OperatorCredentialList{}, nil
}
func (f *opCreds1455) Put(_ context.Context, name string, _ []byte, _ persistence.AdminAuditEntry) error {
	f.calls = append(f.calls, "put "+name)
	return nil
}
func (f *opCreds1455) Delete(_ context.Context, name string, _ persistence.AdminAuditEntry) (bool, error) {
	f.calls = append(f.calls, "delete "+name)
	return true, nil
}
func (f *opCreds1455) Refresh(context.Context) (api.OperatorCredentialsRefresh, error) {
	return api.OperatorCredentialsRefresh{}, nil
}

// GitHub #1455 (promised by #625, review a155): in managed hosting the public
// listener refuses an admin-class key on the operator-credentials paths, and
// the operations listener serves the same request. Found at: review. Test at:
// integration (the production servers, router and sign-in middleware).
func TestOperatorCredentials1455_NotOnTheManagedPublicListener(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Hosting.Mode = config.HostingModeManaged
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{instanceAdmin}}
	cfg.API.AuthEnabled = true
	cfg.API.APIKeys = []string{instanceAdmin}
	creds := &opCreds1455{}
	h := api.SetupRoutes(api.NewServer(api.WithAdminConfig(cfg.Admin), api.WithOperatorCredentialsService(creds)), cfg)
	c := &Container{Config: cfg, Logger: zerolog.Nop()}
	pub := serve(t, c.newPublicServer(h, 5*time.Second, 5*time.Second))
	ops := serve(t, newOperationsServer("", h, identityMW, 5*time.Second, 5*time.Second))

	const path = "/api/v1/admin/operator-credentials"
	for _, r := range []struct{ method, path, body, call string }{
		{http.MethodGet, path, "", "list"},
		{http.MethodPut, path + "/CONTEXT7_API_KEY", "v", "put CONTEXT7_API_KEY"},
		{http.MethodDelete, path + "/CONTEXT7_API_KEY", "", "delete CONTEXT7_API_KEY"},
	} {
		do := func(base string) int {
			req, err := http.NewRequest(r.method, base+r.path, strings.NewReader(r.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+instanceAdmin)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		creds.calls = nil
		if code := do(pub); code != http.StatusUnauthorized || len(creds.calls) != 0 {
			t.Errorf("%s %s on the public listener: %d, calls %v", r.method, r.path, code, creds.calls)
		}
		if code := do(ops); code != http.StatusOK || len(creds.calls) != 1 || creds.calls[0] != r.call {
			t.Errorf("%s %s on the operations listener: %d, calls %v", r.method, r.path, code, creds.calls)
		}
	}
}
