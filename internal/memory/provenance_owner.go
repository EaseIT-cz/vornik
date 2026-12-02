package memory

import (
	"os"

	"vornik.io/vornik/internal/fileowner"
)

// ownedByDaemon reports whether the file is owned by the daemon's user. A
// platform whose FileInfo carries no Stat_t refuses (the daemon ships for
// linux), so a daemon-only clone is unusable there rather than unchecked.
func ownedByDaemon(fi os.FileInfo) bool {
	uid, ok := fileowner.UID(fi)
	return ok && uid == os.Geteuid()
}
