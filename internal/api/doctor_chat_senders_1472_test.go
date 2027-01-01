package api

// GitHub #1472: an allowlist admitted a person whose account had lost its
// access, and nothing said so.

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheckChatSendersWithoutAccess_1472(t *testing.T) {
	for _, tc := range []struct {
		name    string
		senders ChatAllowlistSenders
		err     error
		status  string
		says    string
	}{
		{"some", ChatAllowlistSenders{Examined: 5, NoAccess: 2, Unlinked: 1}, nil, "WARNING", "5 entries of the Telegram and Slack allowlists examined; 2 belong to a linked account without access"},
		{"none", ChatAllowlistSenders{Examined: 5, Unlinked: 1}, nil, "OK", "none belongs to an account without access, 1 have no account"},
		{"strict", ChatAllowlistSenders{Strict: true, Examined: 5, NoAccess: 2, Unlinked: 1}, nil, "OK", "1 without an account and 2 without access are refused"},
		{"unreadable", ChatAllowlistSenders{}, errors.New("no such table"), "WARNING", "could not read"},
	} {
		h := &DoctorHandlers{}
		h.SetChatAllowlistSenders(func(context.Context) (ChatAllowlistSenders, error) { return tc.senders, tc.err })
		if c := h.checkChatSendersWithoutAccess(context.Background()); c.Status != tc.status || !strings.Contains(c.Message, tc.says) {
			t.Errorf("%s: %+v", tc.name, c)
		}
	}
	if c := (&DoctorHandlers{}).checkChatSendersWithoutAccess(context.Background()); c.Status != "SKIPPED" {
		t.Errorf("unwired: %+v", c)
	}
}
