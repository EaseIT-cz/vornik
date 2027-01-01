package spawn

import (
	"os"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/agentuser"
)

// effectiveUID is the daemon's own user; a variable so a test can stand in for
// root.
var effectiveUID = os.Geteuid

// rootAgentUID is the uid and gid that a root daemon appears as in an agent
// container when keep-id names none.
const rootAgentUID = 1000

// idSpan is how many ids an agent container gets under a root daemon.
const idSpan = 65536

// usernsValue accepts the config loader's own set: host, private, keep-id, and
// keep-id:uid=N,gid=M (GitHub #1218), which this gate refused until #1565.
func usernsValue(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	_, keepID := agentuser.ParseKeepID(v)
	return keepID || v == "host" || v == "private"
}

// rootKeepID rewrites the flags of an accepted argv for a daemon that runs as
// root, which is how a cluster's worker runs in its container (GitHub #1565).
// Podman's keep-id is made for a rootless podman: under root it maps one range
// across the container's own id ranges and the kernel refuses it. The same
// mapping in parts works: the daemon's user appears as uid N, so the agent owns
// its mounts, has no capability and is not root inside. flags is what stands
// between "run" and the image.
func rootKeepID(flags []string) []string {
	if effectiveUID() != 0 {
		return flags
	}
	uid, gid, keepID, hasUser := rootAgentUID, rootAgentUID, false, false
	out := make([]string, 0, len(flags)+14)
	for i := 0; i < len(flags); i++ {
		name, val, hasEq := strings.Cut(flags[i], "=")
		flag := flags[i : i+1]
		if !hasEq && agentFlags[name].value {
			val, flag = flags[i+1], flags[i:i+2]
			i++
		}
		hasUser = hasUser || name == "--user"
		if name == "--userns" {
			if o, ok := agentuser.ParseKeepID(val); ok {
				uid, gid = o.Mapped(rootAgentUID, rootAgentUID)
				keepID = true
				continue
			}
		}
		out = append(out, flag...)
	}
	if !keepID {
		return flags
	}
	out = append(out, idMaps("--uidmap", uid)...)
	out = append(out, idMaps("--gidmap", gid)...)
	if !hasUser {
		out = append(out, "--user", strconv.Itoa(uid)+":"+strconv.Itoa(gid))
	}
	return out
}

// idMaps shows the daemon's id 0 as id in the container and gives the other
// container ids the daemon's ids 1 to 65535.
func idMaps(flag string, id int) []string {
	part := func(inside, outside, n int) []string {
		return []string{flag, strconv.Itoa(inside) + ":" + strconv.Itoa(outside) + ":" + strconv.Itoa(n)}
	}
	if id == 0 {
		return part(0, 0, idSpan)
	}
	below := min(id, idSpan-1)
	out := append(part(id, 0, 1), part(0, 1, below)...)
	if rest := idSpan - 1 - id; rest > 0 {
		out = append(out, part(id+1, id+1, rest)...)
	}
	return out
}
