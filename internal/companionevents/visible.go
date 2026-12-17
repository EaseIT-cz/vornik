package companionevents

import (
	"fmt"
	"slices"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// Kinds is every event kind, in the order the docs list them.
var Kinds = []string{KindApproval, KindAction, KindRun, KindInbox, KindCredential, KindConnection}

// NormalizeKinds checks a subscription's kinds (GitHub #1115 stage 3): at
// least one, each a known kind; duplicates are dropped and the result is in
// Kinds order, so two subscribes naming one set store the same list.
func NormalizeKinds(kinds []string) ([]string, error) {
	if len(kinds) == 0 {
		return nil, fmt.Errorf("kinds is empty; name at least one of %s", strings.Join(Kinds, ", "))
	}
	for _, k := range kinds {
		if !slices.Contains(Kinds, k) {
			return nil, fmt.Errorf("%q is not an event kind; the kinds are %s", k, strings.Join(Kinds, ", "))
		}
	}
	out := make([]string, 0, len(kinds))
	for _, k := range Kinds {
		if slices.Contains(kinds, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// Visible reports whether key, holding a subscription to kinds, may receive
// ev (design section E): the kind is subscribed, and the event is in the
// key's reach. Approvals and credentials are namespace events, seen by the
// key of that namespace; actions, runs, inbox items and connections are
// project events, seen by a key that covers the project. An event without
// the field its kind is judged by is seen by nobody.
func Visible(ev persistence.CompanionEvent, kinds []string, key *persistence.APIKey) bool {
	if key == nil || !slices.Contains(kinds, ev.Kind) {
		return false
	}
	switch ev.Kind {
	case KindApproval, KindCredential:
		return ev.Namespace != "" && key.AgentNamespace != "" && ev.Namespace == key.AgentNamespace
	case KindAction, KindRun, KindInbox, KindConnection:
		return ev.ProjectID != "" && key.CoversProject(ev.ProjectID)
	}
	return false
}
