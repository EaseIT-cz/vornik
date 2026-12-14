package config

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/mcpauth"
)

// GitHub #1099 (18-security-and-tenancy.md, "Amendment 2026-12-13 (#1099) —
// marketplace mode"): a self-hosted Marketplace instance is self hosting plus
// a loopback-only operations listener. Each row of the design's M3 table is a
// case here.

func marketplaceConfig() *Config {
	c := baseValidConfig()
	c.API.AuthEnabled = true
	c.API.APIKeys = []string{"sk-instance-admin"}
	c.Admin.Enabled = true
	c.Admin.AllowedKeys = []string{"sk-instance-admin"}
	c.Hosting.Mode = HostingModeMarketplace
	c.Hosting.OperationsAddress = "127.0.0.1:8081"
	return c
}

func TestHostingConfig1099_MarketplaceLoads(t *testing.T) {
	if err := marketplaceConfig().Validate(); err != nil {
		t.Fatalf("a marketplace config with a loopback operations address: %v", err)
	}
	v6 := marketplaceConfig()
	v6.Hosting.OperationsAddress = "[::1]:8081"
	if err := v6.Validate(); err != nil {
		t.Fatalf("[::1] operations address: %v", err)
	}
}

func TestHostingConfig1099_MarketplaceTable(t *testing.T) {
	refused := []struct {
		name string
		mut  func(*Config)
		want string
	}{
		{"auth off", func(c *Config) { c.API.AuthEnabled = false }, "api.auth_enabled"},
		{"no operations address", func(c *Config) { c.Hosting.OperationsAddress = "" }, "hosting.operations_address"},
		{"address equals server.address", func(c *Config) { c.Server.Address = "127.0.0.1:8081" }, "must differ from server.address"},
		{"private address", func(c *Config) { c.Hosting.OperationsAddress = "10.0.0.5:8081" }, "loopback"},
		{"public address", func(c *Config) { c.Hosting.OperationsAddress = "203.0.113.5:8081" }, "loopback"},
		{"host name", func(c *Config) { c.Hosting.OperationsAddress = "localhost:8081" }, "IP literal"},
		{"admin off", func(c *Config) { c.Admin.Enabled = false }, "admin.enabled"},
		{"no admin key", func(c *Config) { c.Admin.AllowedKeys = nil }, "admin.allowed_keys"},
		{"admin key not authenticating", func(c *Config) { c.API.APIKeys = []string{"sk-other"} }, "every admin.allowed_keys entry in api.api_keys"},
		{"previous admin key", func(c *Config) { c.Hosting.PreviousAdminAPIKey = "sk-instance-admin" }, "hosting.previous_admin_api_key"},
		{"backup bucket", func(c *Config) { c.Hosting.BackupBucket = "b" }, "hosting.backup_bucket"},
		{"model hosts", func(c *Config) { c.Hosting.ModelHosts = []string{"gw.internal"} }, "hosting.model_hosts"},
		{"image servers", func(c *Config) { c.Hosting.ImageServers = []string{"127.0.0.1:9000"} }, "hosting.image_servers"},
		{"instance id", func(c *Config) { c.Hosting.InstanceID = "i-1" }, "hosting.instance_id"},
		{"router provider", func(c *Config) {
			c.MCP.Servers = []MCPServerConfig{{Name: "s", Transport: "sse", URL: "https://m.example.com", Auth: mcpauth.Auth{RouterProvider: "google"}}}
		}, "auth.router_provider"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			c := marketplaceConfig()
			tc.mut(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want an error naming %q", err, tc.want)
			}
		})
	}
	// Self semantics: what managed requires and marketplace does not.
	allowed := []struct {
		name string
		mut  func(*Config)
	}{
		{"metrics.require_admin off", func(c *Config) { c.Metrics.RequireAdmin = false }},
		{"no managed defaults (no real_ip, no per-IP limit)", func(c *Config) {
			c.Server.RealIP.Enabled = false
			c.API.RateLimit.PerIP.RPS = 0
		}},
		{"a stdio MCP server", func(c *Config) {
			c.MCP.Servers = []MCPServerConfig{{Name: "s", Transport: "stdio", Command: "x"}}
		}},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			c := marketplaceConfig()
			tc.mut(c)
			if err := c.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want marketplace to keep self semantics here", err)
			}
		})
	}
}

// M1/M2/M3a: the predicates. OperationsListener is the only one marketplace
// shares with managed; Managed() and agent hardening stay managed-only.
func TestHostingConfig1099_Predicates(t *testing.T) {
	for _, tc := range []struct {
		mode                     string
		managed, market, opsList bool
	}{
		{"", false, false, false},
		{HostingModeSelf, false, false, false},
		{HostingModeManaged, true, false, true},
		{HostingModeMarketplace, false, true, true},
	} {
		h := HostingConfig{Mode: tc.mode}
		if h.Managed() != tc.managed || h.Marketplace() != tc.market || h.OperationsListener() != tc.opsList {
			t.Errorf("mode %q: Managed=%v Marketplace=%v OperationsListener=%v", tc.mode, h.Managed(), h.Marketplace(), h.OperationsListener())
		}
	}
	off := false
	r := RuntimeConfig{AgentReadOnlyRoot: &off, AgentPidsLimit: 100}
	if ro, pids := r.AgentHardening(HostingConfig{Mode: HostingModeMarketplace}); ro || pids != 100 {
		t.Errorf("marketplace agent hardening = (%v, %d), want the operator's settings (false, 100)", ro, pids)
	}
	c := marketplaceConfig()
	c.Runtime.AgentReadOnlyRoot = &off
	if err := c.Validate(); err != nil {
		t.Errorf("marketplace with agent_read_only_root false: %v (self semantics)", err)
	}
}

// The self branch's refusals keep their exact messages after the move into
// refuseManagedOnlyKeys.
func TestHostingConfig1099_SelfMessagesUnchanged(t *testing.T) {
	c := baseValidConfig()
	c.Hosting.InstanceID = "i-1"
	err := c.Validate()
	if err == nil || err.Error() != "hosting.image_servers, hosting.instance_id and hosting.oauth_redirect_uri are set but hosting.mode is not managed" {
		t.Fatalf("self branch message changed: %v", err)
	}
}
