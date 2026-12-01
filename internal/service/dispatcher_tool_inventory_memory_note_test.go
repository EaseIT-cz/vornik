package service

// Reference host, 2026-11-28: the admin inventory showed remember as
// "available" while the only granted channel was email, so the operator could
// not see why a Telegram chat refused to save. The remember row names the
// granted channels by project. Design: 2026-07-30-chat-memory-write-design.md,
// Amendment 2026-11-28.

import (
	"testing"

	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/registry"
)

func TestMemoryWriteGrantNote(t *testing.T) {
	granted := fakeProjectLister{projects: []*registry.Project{
		{ID: "assistant", Memory: registry.ProjectMemory{WriteChannels: []string{"email"}}},
		{ID: "family", Memory: registry.ProjectMemory{WriteChannels: []string{"telegram", "email"}}},
		{ID: "dev"},
		nil,
	}}
	if got, want := memoryWriteGrantNote(granted), "granted on: email (assistant), email, telegram (family)"; got != want {
		t.Errorf("note = %q, want %q", got, want)
	}
	none := fakeProjectLister{projects: []*registry.Project{{ID: "dev"}}}
	if got, want := memoryWriteGrantNote(none), "granted on no channel: set memory.write_channels in a project"; got != want {
		t.Errorf("note = %q, want %q", got, want)
	}
	if got := memoryWriteGrantNote(nil); got != "" {
		t.Errorf("no project source: note = %q, want empty", got)
	}
}

func TestDispatcherToolInventory_RememberRowCarriesTheGrantNote(t *testing.T) {
	agent := dispatcher.NewAgent(nil, nil, nil, nil, nil)
	inv := newDispatcherToolInventory(agent, fakeProjectLister{projects: []*registry.Project{
		{ID: "assistant", Memory: registry.ProjectMemory{WriteChannels: []string{"email"}}},
	}})
	for _, r := range inv.DispatcherTools() {
		if r.Name == "remember" {
			if r.Note != "granted on: email (assistant)" {
				t.Errorf("remember note = %q", r.Note)
			}
			return
		}
	}
	t.Fatal("no remember row")
}
