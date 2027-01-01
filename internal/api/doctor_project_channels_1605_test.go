package api

import (
	"strings"
	"testing"
)

func TestCheckProjectChannels1605(t *testing.T) {
	h := &DoctorHandlers{}
	if c := h.checkProjectChannels(); c.Status != "SKIPPED" {
		t.Errorf("not wired: %+v", c)
	}
	running, off := 0, []ChannelOff(nil)
	h.SetProjectChannels(func() (int, []ChannelOff) { return running, off })
	if c := h.checkProjectChannels(); c.Status != "SKIPPED" {
		t.Errorf("none configured: %+v", c)
	}
	running = 2
	if c := h.checkProjectChannels(); c.Status != "OK" || !strings.Contains(c.Message, "all 2") {
		t.Errorf("all run: %+v", c)
	}
	off = []ChannelOff{{"shop", "slack", `project "shop" slack: bot_token_env "X" is unset or empty`}}
	if c := h.checkProjectChannels(); c.Status != "ERROR" || !strings.Contains(c.Message, "1 of 3") || !strings.Contains(c.Message, `"shop" slack`) || !strings.Contains(c.Message, "restart") {
		t.Errorf("one off: %+v", c)
	}
}
