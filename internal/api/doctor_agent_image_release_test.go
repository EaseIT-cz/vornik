package api

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentimage"
)

func TestDoctorAgentImageRelease(t *testing.T) {
	at := time.Date(2027, 1, 5, 8, 0, 0, 0, time.UTC)
	result := func(v agentimage.Verdict, version string) agentimage.Result {
		return agentimage.Result{Verdict: v, Found: agentimage.Image{Present: version != "", Version: version}}
	}
	installed := result(agentimage.Outdated, "main-5712c85d531a")
	installed.Installed = "sha256:ab"
	// Found by the package check of 2026-12-24: on a host without an agent image
	// the row named an old image that never was.
	fetched := result(agentimage.Missing, "")
	fetched.Installed = "sha256:ab"
	unverified := result(agentimage.Right, "2027.1.0")
	unverified.Unverified = "offline"
	for name, c := range map[string]struct {
		st     AgentImageStatus
		status string
		says   string
	}{
		"from source":      {AgentImageStatus{At: at}, "SKIPPED", "not a packaged release"},
		"not finished":     {AgentImageStatus{}, "SKIPPED", "not finished"},
		"record broken":    {AgentImageStatus{At: at, Err: errors.New("corrupt")}, "WARNING", "Reinstall the package"},
		"right":            {AgentImageStatus{Release: "2027.1.0", At: at, Result: result(agentimage.Right, "2027.1.0")}, "OK", "is release 2027.1.0's"},
		"right, by name":   {AgentImageStatus{Release: "2027.1.0", At: at, Result: unverified}, "OK", "not compared with the signed digest: offline"},
		"replaced":         {AgentImageStatus{Release: "2027.1.0", At: at, Result: installed}, "OK", "sha256:ab"},
		"fetched":          {AgentImageStatus{Release: "2027.1.0", At: at, Result: fetched}, "OK", "this host had no agent image; the daemon installed release 2027.1.0's, sha256:ab"},
		"October, failed":  {AgentImageStatus{Release: "2027.1.0", At: at, Result: result(agentimage.Outdated, "main-5712c85d531a"), Err: errors.New("no route")}, "WARNING", "build main-5712c85d531a"},
		"off":              {AgentImageStatus{Release: "2027.1.0", At: at, Off: true, Result: result(agentimage.Outdated, "2026.12.7")}, "WARNING", "agent_image_update is off"},
		"local":            {AgentImageStatus{Release: "2027.1.0", At: at, Result: result(agentimage.BuiltHere, "x")}, "WARNING", "left in place"},
		"only names it":    {AgentImageStatus{Release: "2027.1.0", At: at, Result: result(agentimage.NotSigned, "2027.1.0")}, "WARNING", "not the image that release signed"},
		"missing":          {AgentImageStatus{Release: "2027.1.0", At: at, Result: result(agentimage.Missing, "")}, "WARNING", "no agent image"},
		"podman is broken": {AgentImageStatus{Release: "2027.1.0", At: at, Err: errors.New("podman: boom")}, "WARNING", "could not be read"},
	} {
		h := &DoctorHandlers{}
		h.SetAgentImageStatus(func() AgentImageStatus { return c.st })
		got := h.checkAgentImageRelease()
		require.Equal(t, c.status, got.Status, name)
		require.Contains(t, got.Message, c.says, name)
		require.Equal(t, c.st.Err != nil, len(got.Items) == 1, name)
	}
	require.Equal(t, "SKIPPED", (&DoctorHandlers{}).checkAgentImageRelease().Status)
}
