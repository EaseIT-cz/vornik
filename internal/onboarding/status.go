// Package onboarding provides first-run installation detection and
// setup-guide session state for the Vornik daemon.
package onboarding

import (
	"context"
	"strings"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// CommittedSessionChecker is the minimal repository contract the
// detector needs to decide whether the install is already onboarded.
type CommittedSessionChecker interface {
	HasCommitted(ctx context.Context) (bool, error)
	SessionLister
}

// Status is the setup-guide decision payload shared by the UI and API.
// FreshInstall means the guide should auto-open for an admin-capable
// entry point.
type Status struct {
	FreshInstall bool     `json:"fresh_install"`
	Onboarded    bool     `json:"onboarded"`
	Source       string   `json:"source"`
	Reasons      []string `json:"reasons,omitempty"`
}

// Detector resolves the installation onboarding state from durable
// setup rows plus a conservative config heuristic.
type Detector struct {
	Sessions CommittedSessionChecker
	Config   *config.Config
}

// Detect reports whether the guide should auto-open. Durable committed
// onboarding state wins. If there is no committed row yet, the detector
// falls back to a conservative heuristic that treats an install as
// fresh when there is no wired chat backend, no dispatcher project, or
// memory with a half-filled embedding configuration.
func (d Detector) Detect(ctx context.Context) Status {
	if d.Sessions != nil {
		if committed, err := d.Sessions.HasCommitted(ctx); err == nil {
			if committed {
				return Status{
					FreshInstall: false,
					Onboarded:    true,
					Source:       "durable",
				}
			}
		}
	}

	status := Status{Source: "heuristic"}
	if d.Config == nil {
		status.FreshInstall = true
		status.Reasons = append(status.Reasons, "config unavailable")
		return status
	}

	chatConfigured := d.Config.Chat.ProviderConfigured()
	dispatcherPinned := strings.TrimSpace(d.Config.Telegram.DispatcherProjectID) != ""

	if !chatConfigured {
		status.FreshInstall = true
		status.Reasons = append(status.Reasons, "chat backend not wired")
	}
	if m := d.Config.Memory; m.Enabled && !keywordOnlyMemory(m) {
		if strings.TrimSpace(d.Config.Memory.EmbeddingModel) == "" {
			status.FreshInstall = true
			status.Reasons = append(status.Reasons, "memory enabled without embedding model")
		}
		if strings.EqualFold(strings.TrimSpace(d.Config.Memory.EmbeddingProvider), "bedrock") {
			if strings.TrimSpace(d.Config.Memory.Bedrock.Region) == "" {
				status.FreshInstall = true
				status.Reasons = append(status.Reasons, "memory bedrock enabled without region")
			}
		} else if strings.TrimSpace(d.Config.Memory.EmbeddingEndpoint) == "" {
			status.FreshInstall = true
			status.Reasons = append(status.Reasons, "memory enabled without embedding endpoint")
		}
	}
	if !dispatcherPinned {
		status.FreshInstall = true
		status.Reasons = append(status.Reasons, "dispatcher project not pinned")
	}
	if !status.FreshInstall {
		status.Onboarded = true
	}
	return status
}

// keywordOnlyMemory reports memory that is on with no embedding field set:
// what setup writes for keyword_only (GitHub #940), a finished choice and not
// a gap to fill (GitHub #944).
func keywordOnlyMemory(m config.MemoryConfig) bool {
	return strings.TrimSpace(m.EmbeddingProvider+m.EmbeddingEndpoint+m.EmbeddingModel+m.Bedrock.Region) == ""
}

// SessionLister reads an operator's setup sessions, the newest first.
type SessionLister interface {
	ListByOperator(ctx context.Context, operatorID string, pageSize int) ([]*persistence.InstallationOnboardingSession, error)
}

// StepComplete is the session step after which setup starts afresh.
const StepComplete = "complete"

// StepChatSaved is the step a session is at once its chat settings are saved.
const StepChatSaved = "configure-memory"

// OpenSession returns the setup an operator has not finished, nil when there
// is none (GitHub #1354). Only the newest session counts: once a setup is
// finished, an older abandoned one does not come back.
func OpenSession(ctx context.Context, sessions SessionLister, operatorID string) (*persistence.InstallationOnboardingSession, error) {
	if sessions == nil || operatorID == "" {
		return nil, nil
	}
	list, err := sessions.ListByOperator(ctx, operatorID, 1)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	s := list[0]
	if s.CommittedProjectID != nil || s.CommittedAt != nil || s.CancelledAt != nil || s.CurrentStep == StepComplete {
		return nil, nil
	}
	return s, nil
}
