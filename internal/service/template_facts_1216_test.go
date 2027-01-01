package service

import (
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcpauth"
)

// GitHub #1216: the daemon's templates see the scraper from the LIVE
// daemon list, so one registered by a reload counts without a restart.
func TestTemplateDaemonFactsReadsTheLiveList_1216(t *testing.T) {
	c := &Container{Config: &config.Config{}}
	if c.templateDaemonFacts().Scraper {
		t.Fatal("no scraper registered, but the fact says there is")
	}
	live := []config.MCPServerConfig{{Name: "scraper", Transport: "sse", URL: "http://127.0.0.1:8787/sse"}}
	c.daemonMCPLive.Store(&live)
	if !c.templateDaemonFacts().Scraper {
		t.Fatal("the reloaded list has the scraper, but the fact says none")
	}
}

// GitHub #1711: the doctor's scraper_token counts an entry whose secret is not
// set as one that sends no token; the daemon refuses such an entry.
func TestScraperEntryForDoctor_1711(t *testing.T) {
	c := &Container{Config: &config.Config{}, Logger: zerolog.Nop()}
	if c.scraperEntryForDoctor() != nil {
		t.Fatal("an entry with no scraper configured")
	}
	entry := config.MCPServerConfig{Name: "scraper", Transport: "sse", URL: "http://127.0.0.1:8787/sse"}
	sends := func() string {
		live := []config.MCPServerConfig{entry}
		c.daemonMCPLive.Store(&live)
		c.daemonMCPServerConfigs()
		return c.scraperEntryForDoctor().AuthHeaders["Authorization"]
	}
	if sends() != "" {
		t.Fatal("an entry without auth sends a token")
	}
	entry.Auth = mcpauth.Auth{Mode: mcpauth.ModeStatic, ValueFrom: "secret://SCRAPER_AUTH_TOKEN", ValuePrefix: "Bearer "}
	t.Setenv("SCRAPER_AUTH_TOKEN", "")
	if sends() != "" {
		t.Fatal("an entry whose secret is not set sends a token")
	}
	t.Setenv("SCRAPER_AUTH_TOKEN", "tok")
	if sends() != "Bearer tok" { // GitHub #1766: the doctor asks with the token itself
		t.Fatal("an entry whose secret is set does not send it")
	}
}

// GitHub #1216 item 5 (found at production 2026-12-21: GET
// /api/v1/mcp/servers listed nothing until a restart, though the daemon had
// connected the scraper). A daemon that booted with no daemon-wide servers
// left the discovery registry nil, and the API, console and doctor captured
// that nil; the first server added by a reload built a registry none of them
// held. The registry now exists from boot, so a reload reaches its readers.
func TestDiscoveryRegistryExistsFromBootWithNoServers_1216(t *testing.T) {
	c := &Container{Config: &config.Config{}, Logger: zerolog.Nop()}
	c.initMCPRegistry()
	if c.mcpRegistry == nil {
		t.Fatal("no discovery registry at boot: the API would hold nil for good")
	}
	held := c.mcpRegistry
	c.publishDaemonMCPServers([]config.MCPServerConfig{{Name: "scraper", Transport: "sse", URL: "http://127.0.0.1:1/sse"}})
	c.refreshMCPRegistry()
	if c.mcpRegistry != held {
		t.Fatal("the reload replaced the registry the API holds")
	}
	if held.ServerCount() != 1 {
		t.Fatalf("the held registry lists %d servers after the reload, want 1", held.ServerCount())
	}
}
