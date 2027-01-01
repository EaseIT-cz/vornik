package fixitdoctor

// Authority is what the person who clicks Apply may change beyond the project
// of the chat (GitHub #1440, fix-it-doctor-design.md §5.3a). The HTTP layer
// fills it from the request; the dispatcher decides with it, by the STORED
// action. The zero value may change nothing but the project's own things.
type Authority struct {
	// Configuration: the daemon's config.yaml and the swarms. Administrators only, not a
	// managed instance's owner.
	Configuration bool
	// Credentials: the installation-wide credential store. Whoever may use the
	// Credentials page.
	Credentials bool
}

const (
	refusalConfiguration = "Only an administrator can do this."
	refusalCredentials   = "Only an administrator, or the owner of a managed instance, can enter this value."
	refusalUnknown       = "Vornik does not know this action."
)

// Refusal says in one sentence why may does not cover an action of this kind,
// "" when it does. The card and the dispatcher both ask it. A kind without a
// case is refused: a new kind must say here whose decision it is.
func (may Authority) Refusal(kind ActionKind) string {
	switch kind {
	case ActionKindConfigApply, ActionKindConfigApplyGate, ActionKindRoleSetting:
		if !may.Configuration {
			return refusalConfiguration
		}
	case ActionKindSetSecret:
		if !may.Credentials {
			return refusalCredentials
		}
	case ActionKindRetryTask, ActionKindReprobeIntegration, ActionKindLinkOut:
		// The project's own; each handler checks the chat's project.
	default:
		return refusalUnknown
	}
	return ""
}
