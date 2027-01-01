package config

import "strings"

// DefaultNetworkWarning is what the daemon says at its start, and the doctor
// says later, when runtime.default_network gives the agents more network than
// the operator may think; "" for every other value.
//
//   - "host" gives them the host's network. The guard for a role's own
//     network: host (VORNIK_ALLOW_NETWORK_HOST) does not see this setting
//     (GitHub #1471).
//   - Absent or empty gives them the open internet, while the shipped example
//     sets daemon-only (GitHub #1755). "egress" is the same network, chosen,
//     so it is not reported.
//
// Both are reported and not refused or changed, so that an installation that
// relies on them keeps working after an update. The value is read as
// runtime.WithDefaultNetwork reads it: trimmed, and in lower case only ("Host"
// is not a mode, and falls back to daemon-only).
func DefaultNetworkWarning(defaultNetwork string) string {
	switch strings.TrimSpace(defaultNetwork) {
	case "":
		return `runtime.default_network is absent or empty: every agent role that sets no network of its own can reach the internet, and whatever else this host's network lets a container reach. ` +
			`Under runtime: in the configuration file, add "default_network: daemon-only" (no internet; needs server.unix_socket, and a role that needs the internet then sets network: egress), ` +
			`or "default_network: egress" to keep it as it is. Then restart the daemon`
	case "host":
		return `runtime.default_network is "host": every agent role that sets no network of its own shares the network of this host. ` +
			`Such an agent can reach everything the host can, also services that listen only on 127.0.0.1. ` +
			`Set it to "egress" (internet access from the container's own network) or "daemon-only" (no internet; needs server.unix_socket), and restart the daemon`
	}
	return ""
}
