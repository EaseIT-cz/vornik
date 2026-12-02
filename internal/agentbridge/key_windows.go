//go:build windows

package agentbridge

import "errors"

// LoadKey refuses on Windows. Its checks (no symlink, owner and mode on the
// opened descriptor) have no Windows equivalent here, and a weaker check is
// not substituted: the Claude Desktop extension passes the key in
// VORNIK_COMPANION_TOKEN, so the bridge never reads a file there (GitHub
// #672 stage 2, design 25 §E2 item 3).
func LoadKey(string) (string, error) {
	return "", errors.New("key files are not read on Windows: set VORNIK_COMPANION_TOKEN (the Claude Desktop extension does)")
}
