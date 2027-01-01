package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/agentimage"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/imagemanifest"
	"vornik.io/vornik/internal/netguard"
)

// agentImageRetry is the pause after a check that failed. A release signs its
// agent image about two hours after its package, so an early upgrade needs a
// second try.
const agentImageRetry = time.Hour

// agentImageCheck puts the agent image of the daemon's release in place when
// the daemon starts (GitHub #1291). It starts with the other work, so a held
// daemon does not touch the image before its release.
type agentImageCheck struct {
	release agentimage.Release // no name: not a packaged release
	off     bool
	store   agentimage.Store
	digests agentimage.Digests
	retry   time.Duration
	status  atomic.Pointer[api.AgentImageStatus]
}

// AgentImageSubsystem owns the check.
type AgentImageSubsystem struct{ check *agentImageCheck }

// NewAgentImageSubsystem returns the subsystem before Build gives it its check.
func NewAgentImageSubsystem() *AgentImageSubsystem { return &AgentImageSubsystem{} }

// Name implements Subsystem.
func (s *AgentImageSubsystem) Name() string { return "agent_image" }

// Build takes the wired check, or skips a daemon without agents.
func (s *AgentImageSubsystem) Build(deps *BuildDeps) error {
	if deps == nil || deps.Container == nil || deps.agentImage == nil {
		return SubsystemSkipped("this daemon runs no agents")
	}
	s.check = deps.agentImage
	return nil
}

// Start checks the image in the background.
func (s *AgentImageSubsystem) Start(ctx context.Context) error {
	if s == nil || s.check == nil {
		return nil
	}
	c := containerFromDetectorCtx(ctx)
	if c == nil {
		return errors.New("no container in the start context")
	}
	// Not in Build: Run sets the container's version after it was built.
	if !s.check.setRelease(c.imageRecord, c.Version(), c.Logger) {
		return nil
	}
	last := ""
	go s.check.run(ctx, func(st api.AgentImageStatus) {
		// An offline host tries every hour: say it once.
		now := fmt.Sprint(st.Result.Verdict, st.Result.Installed, st.Result.Unverified, st.Err)
		if now == last {
			return
		}
		last = now
		ev := c.Logger.Info()
		if st.Err != nil {
			ev = c.Logger.Warn().Err(st.Err).Dur("next_try", s.check.retry)
		}
		ev.Str("release", st.Release).Str("verdict", string(st.Result.Verdict)).Str("found", st.Result.Found.Version).
			Str("installed", st.Result.Installed).Str("not_compared", st.Result.Unverified).
			Msg("agent image checked against the daemon's release")
	})
	return nil
}

// Stop has nothing to end: the check runs on the start context.
func (s *AgentImageSubsystem) Stop(context.Context) error { return nil }

// newAgentImageCheck wires the check; initScheduler calls it once the runtime
// manager exists.
func (c *Container) newAgentImageCheck() *agentImageCheck {
	return &agentImageCheck{
		off:     c.Config.Runtime.AgentImageUpdate == config.AgentImageUpdateOff,
		store:   c.runtimeManager.AgentImageStore(),
		digests: agentimage.SignedDigests(netguard.NewGuardedClient(30*time.Second), agentimage.ReleasesURL),
		retry:   agentImageRetry,
	}
}

// setRelease finds the release this daemon is packaged as. False: none, so
// there is nothing to check.
func (a *agentImageCheck) setRelease(load func() (*imagemanifest.ReleaseRecord, error), version string, log zerolog.Logger) bool {
	if load == nil {
		load = func() (*imagemanifest.ReleaseRecord, error) {
			return imagemanifest.LoadReleaseRecord(imagemanifest.RecordPath)
		}
	}
	rec, err := load()
	if errors.Is(err, imagemanifest.ErrRecordAbsent) {
		err = nil
	}
	rel, ok := agentimage.PackagedRelease(rec, version)
	if err != nil {
		log.Warn().Err(err).Msg("the package's image record cannot be read, so the agent image is not checked against the release")
	}
	if !ok {
		a.status.Store(&api.AgentImageStatus{Off: a.off, Err: err, At: time.Now()})
		return false
	}
	a.release = rel
	return true
}

// run checks until the image is known to be right, or the operator must act.
func (a *agentImageCheck) run(ctx context.Context, done func(api.AgentImageStatus)) {
	for {
		st := a.once(ctx)
		if ctx.Err() != nil {
			return
		}
		a.status.Store(&st)
		done(st)
		if st.Err == nil && (a.off || st.Result.Unverified == "") {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.retry):
		}
	}
}

func (a *agentImageCheck) once(ctx context.Context) api.AgentImageStatus {
	mode := agentimage.Replace
	if a.off {
		mode = agentimage.Report
	}
	res, err := agentimage.Ensure(ctx, a.release, a.store, a.digests, mode)
	return api.AgentImageStatus{Release: a.release.Name, Off: a.off, Result: res, Err: err, At: time.Now()}
}

// Status is what doctor's agent_image_release reports.
func (a *agentImageCheck) Status() api.AgentImageStatus {
	if st := a.status.Load(); st != nil {
		return *st
	}
	return api.AgentImageStatus{Off: a.off}
}
