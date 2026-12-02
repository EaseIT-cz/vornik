//go:build windows

package artifacts

import (
	"errors"
	"os"
)

// OpenRegularNoFollow refuses on Windows: there is no O_NOFOLLOW to open the
// final component without following it, and an open that follows links is
// not offered in its place (GitHub #672 stage 2, design 25 §E2 item 3).
func OpenRegularNoFollow(string) (*os.File, error) {
	return nil, errors.New("opening an artifact source is not supported on Windows")
}
