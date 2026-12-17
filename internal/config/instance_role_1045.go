package config

import (
	"fmt"
	"slices"
	"strings"
)

// validInstanceRoles are the values instance_role accepts (GitHub #1045).
var validInstanceRoles = []string{"production", "test", "dev"}

// validateInstanceRole refuses an instance_role outside validInstanceRoles.
// A mistyped role, reported as-is or dropped, would mislead the model the
// key exists to inform, so the boot fails instead.
func (c *Config) validateInstanceRole() error {
	if c.InstanceRole == "" || slices.Contains(validInstanceRoles, c.InstanceRole) {
		return nil
	}
	return fmt.Errorf("instance_role %q is not one of %s (or empty for unspecified)",
		c.InstanceRole, strings.Join(validInstanceRoles, ", "))
}
