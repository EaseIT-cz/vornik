package projectdeps

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LockfileError names a lockfile line that cannot support the cache key's
// claim. The line number is carried because "your lockfile is not hash-pinned"
// sends an operator to read a thousand lines by hand.
type LockfileError struct {
	Path    string
	Line    int
	Message string
}

func (e LockfileError) Error() string {
	if e.Line == 0 {
		return fmt.Sprintf("%s: %s", e.Path, e.Message)
	}
	return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Message)
}

// RequireHashPinned refuses a pip lockfile that cannot identify the exact
// bytes that will be installed.
//
// This is the enforcement half of design §3 property 2. A `pip freeze` with
// pinned versions and NO hashes resolves to different wheels over time — a
// re-upload or a yank changes what the same line installs — so keying the
// cache on those bytes would be a claim the key cannot support. Accepted
// producers are `pip-compile --generate-hashes` and `uv pip compile
// --generate-hashes` (design §5.1).
//
// It also keeps the install from running code. The install passes
// --only-binary=:all:, but pip lets the file override the command line, and it
// builds a source archive named by address whatever the options say. So the file
// may hold only what is known to be harmless (GitHub #1722, design §8.17): name
// and version pins with hashes, and the option lines of pipOptions. Anything
// pip could read differently from this function is refused too
// (checkPipText).
//
// Three refusals beyond the obvious ones:
//
//   - `-r` / `-c` includes, because the key is computed over ONE file's bytes
//     and an include puts part of the resolution outside it. A cache hit would
//     then reuse a materialisation whose included file has since changed.
//   - a requirement without `==`, because a hash on a floating specifier
//     pins the artifact but not which artifact is chosen.
//   - a requirement that is an address or a path, or that carries any option
//     but --hash: pip honours --no-binary there as well.
func RequireHashPinned(path string, content []byte) error {
	if err := checkPipText(path, content); err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var (
		lineNo      int
		startLine   int
		logical     strings.Builder
		open        bool
		requirement bool
	)
	flush := func() error {
		if !open {
			return nil
		}
		open = false
		stmt := strings.TrimSpace(logical.String())
		logical.Reset()
		if stmt == "" {
			return nil
		}
		return checkPipStatement(path, startLine, stmt, &requirement)
	}

	for sc.Scan() {
		lineNo++
		line := stripPipComment(sc.Text())
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if !open {
			open = true
			startLine = lineNo
		}
		if strings.HasSuffix(trimmed, `\`) {
			logical.WriteString(strings.TrimSuffix(trimmed, `\`))
			logical.WriteString(" ")
			continue
		}
		logical.WriteString(trimmed)
		if err := flush(); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return LockfileError{Path: path, Message: fmt.Sprintf("could not be read: %v", err)}
	}
	if err := flush(); err != nil {
		return err
	}

	if !requirement {
		// An empty or options-only lockfile would materialise an empty
		// tree and mount it, so every import would still fail — with a
		// cache that reports itself healthy. Refuse instead: a project
		// that needs nothing should declare no manifest (design §5.4).
		return LockfileError{Path: path, Message: "declares no requirements — a project that needs no dependencies should omit the manifest entry rather than point at an empty lockfile"}
	}
	return nil
}

// checkPipStatement judges one logical line (continuations already joined).
func checkPipStatement(path string, line int, stmt string, sawRequirement *bool) error {
	fields := strings.Fields(stmt)
	head := fields[0]

	switch {
	case head == "-r" || head == "-c" || strings.HasPrefix(head, "--requirement") || strings.HasPrefix(head, "--constraint"):
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q puts part of the resolution outside this file, and the cache key is computed over this file's bytes alone — inline the included requirements", head)}
	case strings.HasPrefix(head, "-e") || strings.HasPrefix(head, "--editable"):
		return LockfileError{Path: path, Line: line, Message: "an editable install resolves from a working tree rather than from pinned bytes; it cannot be content-addressed"}
	case strings.HasPrefix(head, "-"):
		return checkPipOption(path, line, fields)
	}

	*sawRequirement = true
	if !strings.Contains(stmt, "--hash=") {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q carries no --hash=; regenerate the lockfile with pip-compile --generate-hashes or uv pip compile --generate-hashes", head)}
	}
	if !strings.Contains(head, "==") {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q is not pinned with ==; a hash on a floating specifier pins the artifact but not which artifact is chosen", head)}
	}
	if !pipPin.MatchString(head) {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q is not a package name and version; pip would build a source archive named by address or path, which runs its code", head)}
	}
	if len(fields) > 1 && !strings.HasPrefix(fields[1], "-") && !strings.HasPrefix(fields[1], ";") && !strings.HasSuffix(head, ";") {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q after a requirement is neither a marker nor a hash", fields[1])}
	}
	options := false
	for _, f := range fields[1:] {
		options = options || strings.HasPrefix(f, "-")
		if options && !pipHash.MatchString(f) {
			return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("%q: only --hash=<sha256|sha384|sha512>:<hex> may follow a requirement; other options can make the install build and run code", f)}
		}
	}
	return nil
}

var (
	pipPin  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9._,-]*\])?==[A-Za-z0-9.,!+_<>=~-]+;?$`)
	pipHash = regexp.MustCompile(`^--hash=(sha256|sha384|sha512):[0-9A-Fa-f]+$`)
)

// pipOptions are the option lines a lockfile may hold, and whether each takes
// a value: where packages come from, and options that only narrow the choice.
// A list of what is allowed, because pip also accepts shortened spellings
// (--no-b) and gains options. --only-binary is allowed with :all: alone;
// :none: would switch the rule off.
var pipOptions = map[string]bool{
	"-i": true, "--index-url": true, "--extra-index-url": true,
	"-f": true, "--find-links": true, "--trusted-host": true,
	"--only-binary": true,
	"--no-index":    false, "--prefer-binary": false, "--pre": false, "--require-hashes": false,
}

// checkPipOption accepts one option of pipOptions alone on its line.
func checkPipOption(path string, line int, fields []string) error {
	name, value, joined := strings.Cut(fields[0], "=")
	rest := fields[1:]
	takesValue, known := pipOptions[name]
	if !known {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("the option %q is not allowed in a lockfile: it could make the install build and run code. Allowed: --index-url, --extra-index-url, --find-links, --trusted-host, --no-index, --prefer-binary, --pre, --require-hashes and --only-binary :all:", name)}
	}
	if takesValue && !joined && len(rest) > 0 {
		value, rest = rest[0], rest[1:]
	}
	if len(rest) > 0 || (!takesValue && joined) || (takesValue && value == "") ||
		strings.HasPrefix(value, "-") || strings.ContainsAny(value, `"'\`) {
		return LockfileError{Path: path, Line: line, Message: fmt.Sprintf("the option %q must stand alone on its line, with a plain value if it takes one", name)}
	}
	if name == "--only-binary" && value != ":all:" {
		return LockfileError{Path: path, Line: line, Message: "--only-binary may only be :all: in a lockfile; any other value could let the install build and run code"}
	}
	return nil
}

// checkPipText refuses text that pip splits into other lines than this package
// does: a byte order mark or a "coding:" comment changes the encoding, and
// Python ends a line at a lone carriage return, a form feed and other
// characters. An option hidden that way would look like part of a comment.
func checkPipText(path string, content []byte) error {
	if !utf8.Valid(content) || bytes.HasPrefix(content, []byte("\ufeff")) {
		return LockfileError{Path: path, Line: 1, Message: "must be plain UTF-8 text without a byte order mark"}
	}
	for i, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if i < 2 && pipCoding.MatchString(line) {
			return LockfileError{Path: path, Line: i + 1, Message: "a coding declaration is not allowed; the file must be UTF-8"}
		}
		for _, c := range line {
			if c != '\t' && unicode.IsControl(c) || c == '\u2028' || c == '\u2029' {
				return LockfileError{Path: path, Line: i + 1, Message: fmt.Sprintf("the character %U is not allowed; pip may read it as the end of the line", c)}
			}
		}
	}
	return nil
}

var pipCoding = regexp.MustCompile(`^\s*#.*coding[:=]`)

// stripPipComment removes a comment as pip does: a # starts one at the start
// of the line or after a space. A # inside a word is part of it.
func stripPipComment(line string) string {
	prev := ' '
	for i, c := range line {
		if c == '#' && unicode.IsSpace(prev) {
			return line[:i]
		}
		prev = c
	}
	return line
}
