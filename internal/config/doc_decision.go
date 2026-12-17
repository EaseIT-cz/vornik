package config

import (
	"errors"
	"strings"
)

// ValidReason is the one check for the reason behind an "internal"
// decision (docs-publishing-design.md, Amendment 2026-12-14, #1118): an
// internal:"<reason>" struct tag and an internalEnv entry both pass through
// it, so a key or variable is only kept off the public reference with a
// stated reason.
func ValidReason(reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("internal tag with an empty reason")
	}
	return nil
}
