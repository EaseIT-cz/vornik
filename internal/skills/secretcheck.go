package skills

import (
	"fmt"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// CheckpointSkill names this check in secret_redaction_audit and the log. It
// is no entry of secrets.checkpoints: its action is always to refuse.
const CheckpointSkill = "skill"

// SecretRefusal scans every text of sk that is stored, with what the memory
// checkpoint scans with (GitHub #1746; knowledge-skill store design §6). A
// skill is refused, never masked: an approved body is bound to its hash, and a
// procedure with a hole in it is not the procedure its author proposed.
//
// It returns the sentence that refuses the skill and the findings by type, or
// "" when nothing was found. The sentence names the field and the kind of
// secret, never the value. A nil d (secrets.enabled: false) examines nothing,
// as at the other checkpoints.
//
// Every writer of a skill calls it before the text goes anywhere else, the
// duplicate check's embedding call included.
func SecretRefusal(d secrets.Detector, sk *persistence.Skill) (refusal string, byType map[string]int) {
	if d == nil || sk == nil {
		return "", nil
	}
	var all []secrets.Finding
	for _, f := range []struct{ name, text string }{
		{"name", sk.Name}, {"description", sk.Description}, {"body", sk.Body},
		{"domain", sk.Domain}, {"tags", strings.Join(sk.Tags, "\n")}, {"roles", strings.Join(sk.Roles, "\n")},
		{"repo_scope", sk.RepoScope}, {"author", sk.Author}, {"confirm_distinct", sk.DistinctJustification},
	} {
		for _, found := range secrets.MemoryFindings(d, []byte(f.text)) {
			if isReference(found) {
				continue
			}
			if refusal == "" {
				refusal = fmt.Sprintf("the skill's %s looks like it holds a secret (%s), so nothing was stored: "+
					"write a placeholder such as <token> in its place, and replace the secret if it was a real one", f.name, found.Type)
			}
			all = append(all, found)
		}
	}
	if refusal == "" {
		return "", nil
	}
	return refusal, secrets.CountByType(all)
}

// isReference reports a labelled value that names where a secret comes from
// and is none itself: a shell variable (token=$TOKEN), a secret://NAME, or a
// call (key = os.environ.get(...)). Procedures are full of them: they are the
// only findings in the skills Vornik ships. A bracket alone is no call: a
// password can hold one.
func isReference(f secrets.Finding) bool {
	return f.Type == secrets.FindingTypeGenericKV &&
		(strings.HasPrefix(f.Match, "$") || strings.HasPrefix(f.Match, "//") || callValue.MatchString(f.Match))
}

// callValue is a name and its bracket; the detector ends the value at a quote
// or a space, so the arguments and the closing bracket can be missing.
var callValue = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*\((?:[A-Za-z0-9_.,]*\)[);,]*)?$`)
