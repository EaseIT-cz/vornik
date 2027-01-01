package webchat

import (
	"net/url"
	"strings"
)

// HistoryKey is the session-store key of a web chat: the view, the signed-in
// person (empty for an API key or an installation without sign-in), the project
// and the browser's chat cookie (web-chat-design.md §10, §11). An empty project
// gives the key of a chat from before #1445.
//
// The two views never share a history (#480 J4), no person reads another's
// (#1416), and no project's page or model another project's (#1445). The cookie
// is the browser's to set, so everything the server knows stands before the
// first colon: a user id holds none, and the project is escaped.
func HistoryKey(operatorView bool, person, project, cookie string) string {
	who := "member"
	if operatorView {
		who = "operator"
	}
	if person != "" {
		who += "@" + person
	}
	if project != "" {
		who += "#" + url.QueryEscape(project)
	}
	return who + ":" + cookie
}

// OperatorHistory reports whether key is of the operator view.
func OperatorHistory(key string) bool {
	rest, ok := strings.CutPrefix(key, "operator")
	return ok && rest != "" && strings.ContainsRune(":@#", rune(rest[0]))
}

// HistoryProject is the project a key names; empty for a key from before #1445.
func HistoryProject(key string) string {
	who, _, _ := strings.Cut(key, ":")
	i := strings.LastIndexByte(who, '#')
	if i < 0 {
		return ""
	}
	project, err := url.QueryUnescape(who[i+1:])
	if err != nil {
		return ""
	}
	return project
}
