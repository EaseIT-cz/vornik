package subjectstore

import (
	"regexp"
	"strings"
	"time"

	"vornik.io/vornik/internal/datasubject"
)

// originValues are a row's origin columns, as the driver scanned them: a
// timestamp may be a time.Time (PostgreSQL) or text (SQLite).
type originValues map[string]any

// date is the column's calendar date, or "" when it is empty or unreadable.
func (v originValues) date(col string) string {
	switch t := v[col].(type) {
	case time.Time:
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("2006-01-02")
	case string:
		if len(t) >= 10 {
			if _, err := time.Parse("2006-01-02", t[:10]); err == nil {
				return t[:10]
			}
		}
	case []byte:
		return originValues{col: string(t)}.date(col)
	}
	return ""
}

// str is the column's text, or "".
func (v originValues) str(col string) string {
	switch t := v[col].(type) {
	case string:
		return strings.TrimSpace(t)
	case []byte:
		return strings.TrimSpace(string(t))
	}
	return ""
}

// vornikID matches persistence.GenerateID's format, <prefix>_<14-digit
// time>_<16 hex>. An origin prints a task or artifact id only in that shape,
// so an id column a writer filled with anything else (a name, a path)
// cannot carry it into an origin (review 42d6 F1).
var vornikID = regexp.MustCompile(`^[a-z]+_[0-9]{14}_[0-9a-f]{16}$`)

// id is the column's value when it is a Vornik-generated id, or "".
func (v originValues) id(col string) string {
	if s := v.str(col); vornikID.MatchString(s) {
		return s
	}
	return ""
}

// on appends " on <date>" when the column has one.
func on(v originValues, col string) string {
	if d := v.date(col); d != "" {
		return " on " + d
	}
	return ""
}

// since appends ", since <date>" when the column has one.
func since(v originValues, col string) string {
	if d := v.date(col); d != "" {
		return ", since " + d
	}
	return ""
}

// The origin builders (GDPR data-subject rights design §4.23, GitHub #472).
// Each names only the row's dates, Vornik's own ids and words from a fixed
// vocabulary; never free text a person or client supplied (a chat id, a
// user agent, a file or source name), because the origin is shown even on a
// shared row whose content Art 15(4) withholds. withIDs is false on a shared
// row: a task or artifact id would tell one person that another's data sits
// under the same task. The voice is neutral, since a subject is often a
// third party named in someone else's message.

func chatTurnOrigin(v originValues, _ bool) string {
	s := "a chat turn sent to this deployment"
	switch id := v.str("chat_id"); {
	case strings.HasPrefix(id, "api:"):
		s += " through the API"
	case id != "":
		s += " in a chat channel"
	}
	return s + on(v, "ts")
}

func taskMessageOrigin(v originValues, withIDs bool) string {
	s := "a message in a task conversation"
	if t := v.id("task_id"); withIDs && t != "" {
		s += " (task " + t + ")"
	}
	return s + on(v, "created_at")
}

func memoryChunkOrigin(v originValues, withIDs bool) string {
	s := "long-term memory derived from correspondence, documents, or chat"
	if d := v.date("created_at"); d != "" {
		s = "long-term memory recorded on " + d
	}
	if !withIDs {
		return s
	}
	if a := v.id("artifact_id"); a != "" {
		return s + " from file " + a
	}
	if t := v.id("task_id"); t != "" {
		return s + " from task " + t
	}
	return s
}

// artifactOriginWords is the closed vocabulary of artifacts.origin an
// origin may print.
var artifactOriginWords = map[string]bool{"upload": true, "task_output": true}

func artifactOrigin(v originValues, withIDs bool) string {
	s := "a file in this deployment"
	if o := v.str("origin"); artifactOriginWords[o] {
		s += " (" + o + ")"
	}
	s += on(v, "created_at")
	if t := v.id("task_id"); withIDs && t != "" {
		s += ", for task " + t
	}
	return s
}

func extractedDocumentOrigin(v originValues, withIDs bool) string {
	s := "text extracted from an uploaded file"
	if d := v.date("extracted_at"); d != "" {
		s = "text extracted on " + d
	}
	if a := v.id("source_artifact_id"); withIDs && a != "" {
		s += " from file " + a
	}
	return s
}

func channelSessionOrigin(v originValues, _ bool) string {
	s := "the running history of a conversation with this deployment"
	if k := v.str("kind"); datasubject.KnownChannelKind(k) {
		s += " on " + k
	}
	return s + since(v, "created_at")
}

func knowledgeEntityOrigin(v originValues, _ bool) string {
	return "an entity extracted from ingested content" + on(v, "created_at")
}

func operatorProfileOrigin(v originValues, _ bool) string {
	return "the profile this assistant keeps about you" + since(v, "created_at")
}

func userIdentityOrigin(v originValues, _ bool) string {
	s := "your identity mapping for a channel"
	if c := v.str("channel"); datasubject.KnownChannelKind(c) {
		s = "your identity on " + c
	}
	return s + since(v, "created_at")
}
