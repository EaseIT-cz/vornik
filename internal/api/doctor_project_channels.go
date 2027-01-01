package api

import (
	"fmt"
	"strings"
)

// ChannelOff is a project's Slack, e-mail or GitHub channel that could not be
// built when the daemon started.
type ChannelOff struct{ Project, Channel, Reason string }

// SetProjectChannels gives checkProjectChannels the number of channels that
// run and those that are off. Asked at each run.
func (h *DoctorHandlers) SetProjectChannels(f func() (running int, off []ChannelOff)) {
	if h != nil {
		h.projectChannels = f
	}
}

// checkProjectChannels names the channels that are off. Since GitHub #1605 one
// project's faulty channel no longer stops the daemon, so this and the log are
// where it is said.
func (h *DoctorHandlers) checkProjectChannels() DoctorCheck {
	c := DoctorCheck{Name: "project_channels", Status: "SKIPPED", Message: "no project has a Slack, e-mail or GitHub App channel of its own"}
	if h.projectChannels == nil {
		return c
	}
	running, off := h.projectChannels()
	switch {
	case len(off) > 0:
		c.Status = "ERROR"
		lines := make([]string, len(off))
		for i, o := range off {
			lines[i] = "- " + o.Channel + ": " + o.Reason
		}
		c.Message = fmt.Sprintf("%d of %d channel(s) are off since the start; nobody gets an answer there:\n%s", len(off), running+len(off), strings.Join(lines, "\n")) +
			"\n  -> correct the named setting in the project's file, or store the named secret, then restart Vornik"
	case running > 0:
		c.Status, c.Message = "OK", fmt.Sprintf("all %d channel(s) were built", running)
	}
	return c
}
