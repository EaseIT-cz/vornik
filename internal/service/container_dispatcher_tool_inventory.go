package service

import (
	"sort"
	"strings"

	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/ui"
)

// dispatcherToolInventoryAdapter bridges dispatcher.Agent.InventoryTools
// to ui.DispatcherToolInventory. Translates between the two
// near-identical row types so the ui package stays free of the
// internal/dispatcher import that would otherwise pull the chat
// client + tool executor into its test binary.
type dispatcherToolInventoryAdapter struct {
	agent *dispatcher.Agent
	// projects names the channels remember may write from (its row's note).
	projects projectLister
}

// newDispatcherToolInventory wraps the boot-time dispatcher agent
// into the UI-facing inventory source. Returns nil when no agent
// is wired so the admin page falls through to its "not wired"
// empty state.
func newDispatcherToolInventory(agent *dispatcher.Agent, projects projectLister) ui.DispatcherToolInventory {
	if agent == nil {
		return nil
	}
	return &dispatcherToolInventoryAdapter{agent: agent, projects: projects}
}

// memoryWriteGrantNote lists the channels each project lets write memory
// from (memory.write_channels), so "available" on the admin page is not read as
// "available everywhere" (2026-11-28: a Telegram chat was refused while only
// email was granted). Empty when there is no project source.
func memoryWriteGrantNote(projects projectLister) string {
	if projects == nil {
		return ""
	}
	var parts []string
	for _, p := range projects.ListProjects() {
		if p == nil || len(p.Memory.WriteChannels) == 0 {
			continue
		}
		chans := append([]string(nil), p.Memory.WriteChannels...)
		sort.Strings(chans)
		parts = append(parts, strings.Join(chans, ", ")+" ("+p.ID+")")
	}
	if len(parts) == 0 {
		return "granted on no channel: set memory.write_channels in a project"
	}
	sort.Strings(parts)
	return "granted on: " + strings.Join(parts, ", ")
}

// DispatcherTools implements ui.DispatcherToolInventory. Pulls a
// fresh snapshot per call (the underlying state can flip after
// boot — e.g. SetEmailSender lands later once email channels are
// built — so per-request is the right cadence).
func (a *dispatcherToolInventoryAdapter) DispatcherTools() []ui.AdminDispatcherToolRow {
	if a == nil || a.agent == nil {
		return nil
	}
	infos := a.agent.InventoryTools()
	out := make([]ui.AdminDispatcherToolRow, 0, len(infos))
	for _, i := range infos {
		out = append(out, ui.AdminDispatcherToolRow{
			Name:           i.Name,
			Description:    i.Description,
			BackingService: i.BackingService,
			Available:      i.Available,
			Note:           a.note(i.Name),
		})
	}
	return out
}

// note is the operator-facing qualifier for one tool's row.
func (a *dispatcherToolInventoryAdapter) note(tool string) string {
	switch tool {
	case "remember", "memory_correct", "memory_forget": // one grant (GitHub #1703)
		return memoryWriteGrantNote(a.projects)
	}
	return ""
}
