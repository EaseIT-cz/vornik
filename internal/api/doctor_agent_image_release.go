package api

import (
	"fmt"
	"time"

	"vornik.io/vornik/internal/agentimage"
)

// AgentImageStatus is what the daemon's own check of the agent image last
// found (GitHub #1291). The zero At means that it has not finished yet.
type AgentImageStatus struct {
	Release string // the daemon's release; empty when it is not a packaged one
	Off     bool   // runtime.agent_image_update is off
	Result  agentimage.Result
	Err     error
	At      time.Time
}

// SetAgentImageStatus wires the source of agent_image_release.
func (h *DoctorHandlers) SetAgentImageStatus(fn func() AgentImageStatus) {
	if h == nil {
		return
	}
	h.agentImageStatus = fn
}

// checkAgentImageRelease reports what the daemon's check found. It starts no
// program: the check runs when the daemon starts, never on a request.
func (h *DoctorHandlers) checkAgentImageRelease() DoctorCheck {
	c := DoctorCheck{Name: "agent_image_release", Status: "SKIPPED"}
	if h == nil || h.agentImageStatus == nil {
		c.Message = "this daemon runs no agents"
		return c
	}
	st := h.agentImageStatus()
	const fix = "Fix: `vornikctl doctor --fix` on the host"
	found := "it names no version"
	if v := st.Result.Found.Version; v != "" {
		found = "it is build " + v
	}
	if st.Err != nil {
		c.Items = []string{fmt.Sprintf("last try %s: %v", st.At.UTC().Format(time.RFC3339), st.Err)}
	}
	switch {
	case st.At.IsZero():
		c.Message = "the check of the agent image has not finished yet"
	case st.Release == "" && st.Err != nil:
		c.Status = "WARNING"
		c.Message = "the package's image record cannot be read, so the agent image is not checked. Reinstall the package"
	case st.Release == "":
		c.Message = "not a packaged release, so no agent image is prescribed; image_freshness compares the images of an install from source"
	case st.Result.Installed != "" && !st.Result.Found.Present:
		c.Status = "OK"
		c.Message = fmt.Sprintf("this host had no agent image; the daemon installed release %s's, %s", st.Release, st.Result.Installed)
	case st.Result.Installed != "":
		c.Status = "OK"
		c.Message = fmt.Sprintf("the daemon replaced an agent image that was not release %s's; the new one is %s, the old one is kept as %s",
			st.Release, st.Result.Installed, agentimage.Previous)
	case st.Result.Verdict == agentimage.Right && st.Result.Unverified == "":
		c.Status = "OK"
		c.Message = "the agent image is release " + st.Release + "'s"
	case st.Result.Verdict == agentimage.Right:
		c.Status = "OK"
		c.Message = fmt.Sprintf("the agent image names release %s; not compared with the signed digest: %s", st.Release, st.Result.Unverified)
	case st.Result.Verdict == agentimage.NotSigned:
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("the agent image names release %s, but is not the image that release signed; it was left in place. %s", st.Release, fix)
	case st.Result.Verdict == agentimage.BuiltHere:
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("the agent image is not release %s's: %s, which Vornik did not publish, so it was left in place. %s", st.Release, found, fix)
	case st.Result.Verdict == agentimage.Missing:
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("this host has no agent image of release %s. %s", st.Release, fix)
	case st.Result.Verdict == agentimage.Outdated:
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("the agent image is not release %s's: %s. %s", st.Release, found, fix)
	default:
		c.Status = "WARNING"
		c.Message = "the agent image could not be read"
	}
	if st.Off && c.Status == "WARNING" {
		c.Message += ". runtime.agent_image_update is off, so the daemon does not replace it"
	}
	return c
}
