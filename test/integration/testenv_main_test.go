//go:build !integration
// +build !integration

package integration_test

import (
	"os"
	"testing"

	"vornik.io/vornik/internal/testutil/testenv"
)

// The untagged tests here need no database; the integration build's TestMain
// (migrations_setup_test.go) prepares PostgreSQL.
func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }
