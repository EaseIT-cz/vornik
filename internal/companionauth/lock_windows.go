//go:build windows

package companionauth

import "errors"

// lockFile: the companion bridge reads no key file on Windows yet
// (agentbridge.LoadKey), so a sign-in there is not supported either.
func lockFile(string) (func(), error) {
	return nil, errors.New("vornikctl companion login is not supported on Windows yet; use a companion key")
}
