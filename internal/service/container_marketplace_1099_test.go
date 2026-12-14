package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/listener"
)

// GitHub #1099 (design 18, "Amendment 2026-12-13 (#1099) — marketplace mode",
// M2): a marketplace instance serves the operations listener, as managed does,
// and keeps self hosting's public listener: an admin key works there, since
// the customer is the operator.

func marketplaceServiceConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Hosting.Mode = config.HostingModeMarketplace
	cfg.Hosting.OperationsAddress = "127.0.0.1:0"
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{instanceAdmin}}
	return cfg
}

func TestMarketplaceListeners1099(t *testing.T) {
	cfg := marketplaceServiceConfig()
	c := &Container{Config: cfg, Logger: zerolog.Nop()}
	mux := probeMux(cfg.Admin)

	opsSrv := c.operationsServerFor(mux, identityMW, time.Second, time.Second)
	if opsSrv == nil {
		t.Fatal("marketplace hosting created no operations listener")
	}
	if opsSrv.Addr != "127.0.0.1:0" {
		t.Fatalf("operations listener address %q, want hosting.operations_address", opsSrv.Addr)
	}
	opsSrv.Addr = "" // serve() binds its own loopback port
	ops := serve(t, opsSrv)
	if r := get(t, ops+"/api/v1/probe", instanceAdmin); r.StatusCode != http.StatusNoContent || r.Header.Get("X-Listener") != string(listener.Operations) {
		t.Fatalf("admin key on the operations listener: %d, listener %q", r.StatusCode, r.Header.Get("X-Listener"))
	}

	pub := serve(t, c.newPublicServer(mux, time.Second, time.Second))
	if r := get(t, pub+"/api/v1/probe", instanceAdmin); r.StatusCode != http.StatusNoContent || r.Header.Get("X-Admin") != "true" {
		t.Fatalf("admin key on the public listener: %d, admin %q; want accepted (self semantics, no listener gate)", r.StatusCode, r.Header.Get("X-Admin"))
	}
}

func TestOperationsListenerOnlyWhereConfigured1099(t *testing.T) {
	for mode, want := range map[string]bool{
		"":                            false,
		config.HostingModeSelf:        false,
		config.HostingModeManaged:     true,
		config.HostingModeMarketplace: true,
	} {
		cfg := config.DefaultConfig()
		cfg.Hosting.Mode = mode
		cfg.Hosting.OperationsAddress = "127.0.0.1:8081"
		c := &Container{Config: cfg, Logger: zerolog.Nop()}
		if got := c.operationsServerFor(http.NewServeMux(), identityMW, time.Second, time.Second) != nil; got != want {
			t.Errorf("mode %q: operations listener created = %v, want %v", mode, got, want)
		}
	}
}
