package report

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// Names are the identifiers of this installation, as its configuration spells
// them. A doctor line writes a project's name bare ("acme: no $ cap"), where only
// a list can tell it from a word.
type Names struct {
	Projects, Swarms, Workflows []string
}

// placeholders replaces what names the reporter's organisation in a public issue
// body (report design §13, GitHub #1727): projects, swarms, workflows, people,
// chats, repositories, host names, URLs and paths. One value has one placeholder
// in the whole body (<project-1>, <host-2>), so a reader still sees that two lines
// are about the same thing. The body alone goes through it: a task log for an
// agent (NewLineScrubber) keeps the names, which its reader works with.
type placeholders struct {
	ownHost string
	seen    map[string]string // kind and value -> placeholder
	count   map[string]int
	kinds   map[string]string // a known name, lower case -> its kind
	known   []*regexp.Regexp  // the known names, the longest first
}

func newPlaceholders(ownHost string, n Names) *placeholders {
	p := &placeholders{ownHost: strings.TrimSpace(ownHost), seen: map[string]string{}, count: map[string]int{}, kinds: map[string]string{}}
	var all []string
	add := func(kind string, names []string) {
		for _, name := range names {
			key := strings.ToLower(strings.TrimSpace(name))
			// The product's own name is in every second message.
			if len(key) < 2 || key == "vornik" || p.kinds[key] != "" {
				continue
			}
			p.kinds[key] = kind
			all = append(all, key)
		}
	}
	add("project", n.Projects)
	add("swarm", n.Swarms)
	add("workflow", n.Workflows)
	// The longest first: "acme-payroll" is not "acme" and a rest.
	slices.SortStableFunc(all, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, name := range all {
		p.known = append(p.known, regexp.MustCompile(`(?i)`+regexp.QuoteMeta(name)))
	}
	return p
}

func (p *placeholders) get(kind, value string) string {
	key := strings.ToLower(value)
	if k := p.kinds[key]; k != "" {
		kind = k
	}
	if got := p.seen[kind+"\x00"+key]; got != "" {
		return got
	}
	p.count[kind]++
	got := fmt.Sprintf("<%s-%d>", kind, p.count[kind])
	p.seen[kind+"\x00"+key] = got
	return got
}

// fieldKinds are the log fields and connection settings whose value names
// something of the reporter's. Lower case, without underscores.
var fieldKinds = map[string]string{
	"project": "project", "projectid": "project", "projectname": "project",
	"swarm": "swarm", "swarmid": "swarm", "workflow": "workflow", "workflowid": "workflow",
	"namespace": "namespace", "repo": "repo", "repository": "repo", "branch": "branch",
	"user": "user", "userid": "user", "username": "user", "principal": "user", "sender": "user",
	"owner": "user", "teamid": "user", "device": "device", "database": "database", "dbname": "database",
	"chat": "chat", "chatid": "chat", "channelid": "chat", "session": "chat", "sessionid": "chat",
	"title": "title", "host": "host", "hostname": "host", "address": "host", "addr": "host",
}

const fieldNames = `((?i:project|swarm|workflow|user|team|chat|channel|session)(?:_?(?:id|ID|Id))|(?i:project_?name|project|swarm|workflow|namespace|repository|repo|branch|user_?name|user|principal|sender|owner|device|database|dbname|chat|session|title|hostname|host|address|addr))`

var (
	// A JSON field, also of JSON quoted in JSON (\"project\":\"x\"), and also cut
	// off before its closing quote. A number is a value too: chat ids are.
	reJSONField = regexp.MustCompile(`(\\*")` + fieldNames + `(\\*"\s*:\s*)(\\*"[^"\\]*|-?\d+)`)
	// key=value, as in a connection string or a doctor item.
	rePairField = regexp.MustCompile(`\b` + fieldNames + `=(\\*["']?)([^\s,;)("'\\` + "`" + `]+)`)
	// project "x", as in an error message.
	reQuotedName = regexp.MustCompile(`\b((?i:project|swarm|workflow|namespace|user|repository|database))((?i:\(s\)|s)?\s+\\*["'])([^"'\\]+)`)

	reURL = regexp.MustCompile("\\b([a-zA-Z][a-zA-Z0-9+.-]*://)([^\\s\"'`<>\\\\]*)")
	// A name after what only a network error writes before one.
	reDialed = regexp.MustCompile(`\b((?:dial|read|write) (?:tcp|udp)[46]? |lookup |x509: certificate is valid for |not )([A-Za-z0-9_](?:[A-Za-z0-9_-]|\.[A-Za-z0-9_])*)(…|:\d{1,5}\b|: | on |, )`)
	// A dotted name, with a port or a path. isHost decides.
	reDotted = regexp.MustCompile("(^|[^A-Za-z0-9_.@/<-])((?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\\.)+[A-Za-z][A-Za-z0-9-]*)\\b(:\\d{1,5}\\b)?(/[^\\s\"'`,;:)<>\\\\]*)?")
	rePath   = regexp.MustCompile("(^|[^A-Za-z0-9_.~/<>*-])(/[A-Za-z0-9_.@+-][^\\s\"'`,;:()<>\\\\]*)")
	reRoute  = regexp.MustCompile(`/(projects|swarms|workflows|namespaces|users)/([^/?\s"'<>\\,;)]+)`)
	reExt    = regexp.MustCompile(`\.[a-z]{1,5}$`)
)

// publicHosts are the same for every installation, so they say what failed and not
// whose it is. true: the path is the same for everybody too.
var publicHosts = map[string]bool{
	"localhost": true, "vornik.io": true, "docs.vornik.io": true, "golang.org": true, "go.uber.org": true,
	"google.golang.org": true, "gopkg.in": true, "proxy.golang.org": true, "vuln.go.dev": true,
	"api.openai.com": true, "api.anthropic.com": true, "openrouter.ai": true,
	"generativelanguage.googleapis.com": true, "api.mistral.ai": true, "api.telegram.org": false,
	"slack.com": false, "github.com": false, "api.github.com": false, "gitlab.com": false,
	"docker.io": false, "ghcr.io": false, "quay.io": false, "pypi.org": false,
}

// host replaces a host name. An address is left for the address rules, and this
// machine's name keeps the placeholder it has everywhere.
func (p *placeholders) host(name string) string {
	low := strings.ToLower(strings.TrimSuffix(name, "."))
	if _, public := publicHosts[low]; public || low == "" || strings.ContainsAny(low, "[<") || reIPv4.MatchString(low) {
		return name
	}
	if p.ownHost != "" && strings.EqualFold(low, p.ownHost) {
		return "<host>"
	}
	return p.get("host", low)
}

func (p *placeholders) path(path string) string {
	if path == "" || path == "/" {
		return path
	}
	return p.get("path", path) + reExt.FindString(path)
}

func (p *placeholders) url(scheme, rest string) string {
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority, tail := rest[:end], rest[end:]
	authority = authority[strings.LastIndex(authority, "@")+1:]
	host, port := authority, ""
	if i := strings.LastIndex(authority, ":"); i >= 0 && !strings.HasSuffix(authority, "]") {
		host, port = authority[:i], authority[i:]
	}
	if strings.HasPrefix(host, "[") {
		host = "<ip>" // the address rule asks a token of its own, not one in a URL
	}
	if publicHosts[strings.ToLower(host)] {
		tail, _, _ = strings.Cut(tail, "?")
	} else if tail != "" {
		tail = "/" + strings.TrimPrefix(p.path(tail), "/")
	}
	return scheme + p.host(host) + port + tail
}

// isHost tells a host name from a file, a Go name and a settings key, which are
// written the same way and which a maintainer needs.
func isHost(name, port string) bool {
	labels := strings.Split(name, ".")
	last := labels[len(labels)-1]
	if last != strings.ToLower(last) && name != strings.ToUpper(name) {
		return false // context.Canceled
	}
	last = strings.ToLower(last)
	switch last {
	case "internal", "local", "lan", "corp", "home", "intranet", "localdomain", "private", "example", "test", "svc":
		return true
	case "com", "net", "org", "io", "dev", "app", "cloud", "ai", "eu", "info", "biz", "edu", "gov", "tech", "online", "site":
		return true
	case "md", "sh", "py", "rs", "pl", "so", "ps", "mk", "cc", "go", "js", "ts", "id":
		return false // files, and project.id
	}
	_, icann := publicsuffix.PublicSuffix(last)
	return icann && (len(last) == 2 || port != "")
}

// programPaths are the same on every machine.
var programPaths = regexp.MustCompile(`^/(?:usr|proc|sys|dev|bin|sbin|lib|lib64|healthz|readyz|metrics|v1)(?:/|$)|^/etc/(?:vornik/config\.yaml|os-release|resolv\.conf|hosts|passwd|subuid|subgid)$`)

func (p *placeholders) replace(s string) string {
	s = replaceGroups(reURL, s, func(g []string) string { return p.url(g[1], g[2]) })
	s = reEmail.ReplaceAllString(s, "<email>")
	s = replaceGroups(reJSONField, s, func(g []string) string {
		quote := g[4][:len(g[4])-len(strings.TrimLeft(g[4], `\"`))]
		return g[1] + g[2] + g[3] + quote + p.field(g[2], g[4][len(quote):])
	})
	s = replaceGroups(rePairField, s, func(g []string) string { return g[1] + "=" + g[2] + p.field(g[1], g[3]) })
	s = replaceGroups(reQuotedName, s, func(g []string) string { return g[1] + g[2] + p.field(g[1], g[3]) })
	s = replaceGroups(reDialed, s, func(g []string) string {
		if g[1] == "not " && !strings.Contains(g[2], ".") {
			return g[0]
		}
		return g[1] + p.host(g[2]) + g[3]
	})
	s = replaceGroups(reDotted, s, func(g []string) string {
		if !isHost(g[2], g[3]) {
			return g[0]
		}
		tail := g[4]
		if tail != "" && !publicHosts[strings.ToLower(g[2])] {
			tail = "/" + p.path(tail)
		}
		return g[1] + p.host(g[2]) + g[3] + tail
	})
	s = replaceGroups(rePath, s, func(g []string) string {
		route, _, _ := strings.Cut(g[2], "?")
		if strings.HasPrefix(route, "/api/") || strings.HasPrefix(route, "/ui/") {
			return g[1] + route
		}
		if programPaths.MatchString(g[2]) || reHome.MatchString(g[2]) {
			return g[0] // reHome's turn comes
		}
		return g[1] + p.path(g[2])
	})
	// What is left of an API route is worth reading without the names in it.
	s = replaceGroups(reRoute, s, func(g []string) string {
		return "/" + g[1] + "/" + p.get(strings.TrimSuffix(g[1], "s"), g[2])
	})
	return p.knownNames(s)
}

// field is the value of a field that names something.
func (p *placeholders) field(name, value string) string {
	if value == "" || value[0] == '<' || value[0] == '[' {
		return value
	}
	kind := fieldKinds[strings.ReplaceAll(strings.ToLower(name), "_", "")]
	if kind != "host" {
		return p.get(kind, value)
	}
	host, port, _ := strings.Cut(value, ":")
	if port != "" {
		port = ":" + port
	}
	return p.host(host) + port
}

// knownNames replaces the installation's names where they stand as words, but not
// a log field's key, inside a placeholder, or in Vornik's own package paths.
func (p *placeholders) knownNames(s string) string {
	// "_" ends a word: mcp__acme__list names the project too.
	word := func(i int) bool {
		return i >= 0 && i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i]|0x20 >= 'a' && s[i]|0x20 <= 'z')
	}
	for _, name := range p.known {
		var b strings.Builder
		last := 0
		for _, m := range name.FindAllStringIndex(s, -1) {
			key := strings.HasPrefix(strings.TrimLeft(s[m[1]:], `\`), `":`)
			if key || word(m[0]-1) || word(m[1]) || inPlaceholder(s, m[0], m[1]) {
				continue
			}
			b.WriteString(s[last:m[0]])
			b.WriteString(p.get("", s[m[0]:m[1]]))
			last = m[1]
		}
		s = b.String() + s[last:]
	}
	return s
}

var rePlaceholder = regexp.MustCompile(`<[a-z-]+(?:-\d+)?>|\[REDACTED:[a-z_]*\]|vornik\.io/[A-Za-z0-9_./-]*`)

func inPlaceholder(s string, from, to int) bool {
	for _, m := range rePlaceholder.FindAllStringIndex(s, -1) {
		if m[0] <= from && to <= m[1] {
			return true
		}
	}
	return false
}

// replaceGroups is ReplaceAllStringFunc with the groups of each match.
func replaceGroups(re *regexp.Regexp, s string, f func(groups []string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string { return f(re.FindStringSubmatch(m)) })
}
