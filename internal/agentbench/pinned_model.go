package agentbench

import (
	"fmt"
	"sort"
)

// CheckObservedModels refuses observed role models other than pin, and a
// role that served two models ("a+b"), naming what was served (GitHub #1000,
// public agent benchmark design §7.2 step 5). No roles observed yet is not a
// mismatch: a batch observes only the roles its tasks used.
func CheckObservedModels(observed map[string]string, pin string) error {
	roles := make([]string, 0, len(observed))
	for r := range observed {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	for _, r := range roles {
		if m := observed[r]; m != pin {
			return fmt.Errorf("role %s: the endpoint served %s where the pin was %s", r, m, pin)
		}
	}
	return nil
}

// CheckPinnedModel re-checks a pinned journal's observed models against its
// PinnedModel (design §7.5 item 3, review fa24 F-9). An unpinned journal is
// not checked.
func CheckPinnedModel(j Journal) error {
	if j.Manifest.PinnedModel == "" {
		return nil
	}
	if err := CheckObservedModels(j.Manifest.Arm.Models, j.Manifest.PinnedModel); err != nil {
		return fmt.Errorf("run %s was pinned to %s: %w", j.Manifest.RunID, j.Manifest.PinnedModel, err)
	}
	return nil
}
