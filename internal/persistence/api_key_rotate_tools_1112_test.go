package persistence

import (
	"testing"
	"time"
)

// GitHub #1112: rotation keeps the tool list, and an empty non-nil list
// (offering nothing) stays empty
// rather than becoming nil, which would offer every tool.
func TestAPIKey1112_RotatedCopyKeepsTheToolListAndItsNilness(t *testing.T) {
	k := &APIKey{ID: "a", AllowedTools: []string{"recall"}}
	if got := k.RotatedCopy("b", "h", "p", "test", time.Now()); len(got.AllowedTools) != 1 || got.AllowedTools[0] != "recall" {
		t.Fatalf("rotated tools = %v", got.AllowedTools)
	}
	empty := &APIKey{ID: "a", AllowedTools: []string{}}
	if got := empty.RotatedCopy("b", "h", "p", "test", time.Now()); got.AllowedTools == nil {
		t.Fatal("an empty list became nil on rotation: the key would be offered every tool")
	}
	none := &APIKey{ID: "a"}
	if got := none.RotatedCopy("b", "h", "p", "test", time.Now()); got.AllowedTools != nil {
		t.Fatalf("no list stays no list: %v", got.AllowedTools)
	}
}

// GitHub #1109: rotation keeps the key's default remember expiry.
func TestAPIKey1109_RotatedCopyKeepsTheRememberDefaultTTL(t *testing.T) {
	k := &APIKey{ID: "a", RememberDefaultTTLDays: 3650}
	if got := k.RotatedCopy("b", "h", "p", "test", time.Now()); got.RememberDefaultTTLDays != 3650 {
		t.Fatalf("rotated remember default ttl = %d", got.RememberDefaultTTLDays)
	}
}

// GitHub #1780: an empty workflow list, stored before clearing one wrote NULL,
// reads no files; nil reads them. Rotation must not turn one into the other.
func TestAPIKey1780_RotatedCopyKeepsTheWorkflowListsNilness(t *testing.T) {
	empty := &APIKey{ID: "a", AllowedWorkflows: []string{}}
	if got := empty.RotatedCopy("b", "h", "p", "test", time.Now()); got.AllowedWorkflows == nil {
		t.Fatal("SECURITY: an empty list became nil on rotation: the new key reads files the old one could not")
	}
	none := &APIKey{ID: "a"}
	if got := none.RotatedCopy("b", "h", "p", "test", time.Now()); got.AllowedWorkflows != nil {
		t.Fatalf("no list stays no list: %v", got.AllowedWorkflows)
	}
}
