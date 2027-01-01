package service

import (
	"errors"
	"strings"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/registry"
)

// channelFault is a project's channel that could not be built. It is off, and
// Vornik runs without it (conversation-channel design, update 2026-12-28,
// GitHub #1605).
type channelFault struct {
	kind    string            // "slack", "email", "github_app"
	project *registry.Project // nil: the registered GitHub App's own channel
	err     error             // names a setting or a variable, never a value
}

func (f channelFault) projectID() string {
	if f.project == nil {
		return ""
	}
	return f.project.ID
}

// channelFaults is what a channel builder returns beside the channels it did
// build: an error does not mean that there are none.
type channelFaults []channelFault

func (fs channelFaults) Error() string {
	lines := make([]string, len(fs))
	for i, f := range fs {
		lines[i] = f.err.Error()
	}
	return strings.Join(lines, "; ")
}

func (fs channelFaults) Unwrap() []error {
	out := make([]error, len(fs))
	for i, f := range fs {
		out[i] = f.err
	}
	return out
}

// orNil keeps an empty list from being a non-nil error.
func (fs channelFaults) orNil() error {
	if len(fs) == 0 {
		return nil
	}
	return fs
}

// channelsOff records and logs the channels of one kind that the builder left
// out. The start builds the channels twice (initHTTPServer runs again), so the
// later result replaces the earlier one and a fault is logged once. An error
// of another type is returned: it is not one project's.
func (c *Container) channelsOff(kind string, err error) error {
	var faults channelFaults
	if err != nil && !errors.As(err, &faults) {
		return err
	}
	known := map[string]bool{}
	var all channelFaults
	for _, f := range c.channelFaults {
		if f.kind == kind {
			known[f.err.Error()] = true
		} else {
			all = append(all, f)
		}
	}
	for _, f := range faults {
		if !known[f.err.Error()] {
			c.Logger.Error().Err(f.err).Str("project_id", f.projectID()).Str("channel", f.kind).
				Msg("channel is off: it could not be built; the rest of Vornik runs. Fix the setting and restart")
		}
	}
	all = append(all, faults...)
	c.channelFaults = all
	return nil
}

// channelIsOff reports whether a channel of this kind that fits is off.
func (c *Container) channelIsOff(kind string, fits func(*registry.Project) bool) bool {
	for _, f := range c.channelFaults {
		if f.kind == kind && f.project != nil && fits(f.project) {
			return true
		}
	}
	return false
}

// projectChannels is the doctor's view: how many channels run, and which are off.
func (c *Container) projectChannels() (running int, off []api.ChannelOff) {
	running = len(c.SlackChannels) + len(c.EmailChannels) + len(c.GitHubProjects)
	for _, f := range c.channelFaults {
		off = append(off, api.ChannelOff{Project: f.projectID(), Channel: f.kind, Reason: f.err.Error()})
	}
	return running, off
}
