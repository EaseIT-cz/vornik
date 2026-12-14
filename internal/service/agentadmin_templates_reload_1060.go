package service

import (
	"os"
	"path/filepath"

	"vornik.io/vornik/internal/agentadmin"
)

// The agent admin service's renderer (templates and recipe catalogue) is
// re-read on a config reload, so a connector.yaml the operator writes after
// start reaches the phone's Connectors page without a restart
// (agent-administered design §19.14.12, GitHub #1060).

// rend returns the current renderer. Each call site reads it once.
func (s *agentAdminService) rend() *agentadmin.Renderer { return s.renderer.Load() }

// setRenderer installs r as the current renderer.
func (s *agentAdminService) setRenderer(r *agentadmin.Renderer) { s.renderer.Store(r) }

// logDemotedConnectors says, once per load, why each connector the device
// will not offer is held back (design §19.14.8 item 4).
func (c *Container) logDemotedConnectors(r *agentadmin.Renderer) {
	for name, why := range r.Catalogue().Demoted() {
		c.Logger.Warn().Str("recipe", name).Str("reason", why).Msg("agent admin: a connector is not offered on the device")
	}
}

// reloadAgentTemplates re-reads agent-templates/ into the built service. A
// service not built yet is left alone: its first build, which the next page
// or verb call triggers, reads the tree. A tree that does not load keeps the
// current renderer, so one broken file does not take every agent admin verb
// away, and warn (the reload's warning list, which vornikctl config reload
// prints; nil in tests) names the error. Reloads are serialised by the
// reloader, and the build holds agentAdminMu, so a reload either sees no
// service or a built one.
func (c *Container) reloadAgentTemplates(warn func(string)) {
	c.agentAdminMu.Lock()
	s := c.agentAdminSvc
	c.agentAdminMu.Unlock()
	if s == nil {
		return
	}
	dir := filepath.Join(resolveRegistryConfigDir(c.ConfigPath), "agent-templates")
	r, err := agentadmin.NewRenderer(os.DirFS(dir))
	if err != nil {
		c.Logger.Warn().Err(err).Msg("hot-reload: agent templates did not load; the previous recipe catalogue stays in use")
		if warn != nil {
			warn("agent templates did not load, so the previous recipe catalogue (and its connectors) stays in use: " + err.Error())
		}
		return
	}
	s.setRenderer(r)
	c.logDemotedConnectors(r)
	c.Logger.Info().Int("connectors", len(r.Catalogue().Connectors())).
		Msg("hot-reload: agent templates and recipe catalogue re-read")
}
