package subjectstore

// GitHub #472 (GDPR data-subject rights design §4.23): each item's Art
// 14(2)(f) origin is built from its row's own columns, names only dates,
// Vornik ids and a fixed vocabulary, never free text a person or client
// supplied, carries no id on a shared row, and is in a neutral voice.

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

var day = time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)

// T1 and A1 are ids in persistence.GenerateID's shape, the only shape an
// origin prints.
const (
	T1 = "task_20261120093000_0123456789abcdef"
	A1 = "artifact_20261120093000_fedcba9876543210"
)

func origin(t *testing.T, table datasubject.LinkableTable, v map[string]any) string {
	t.Helper()
	spec, ok := collectorSpecs[table]
	if !ok || spec.origin == nil {
		t.Fatalf("%s has no origin builder", table)
	}
	return spec.origin(originValues(v), true)
}

func TestOrigin472_EachTableNamesItsSource(t *testing.T) {
	cases := []struct {
		table datasubject.LinkableTable
		v     map[string]any
		want  string
	}{
		{datasubject.TableChatAuditLog, map[string]any{"ts": day, "chat_id": "api:Go-http-client/1.1"}, "a chat turn sent to this deployment through the API on 2026-11-20"},
		{datasubject.TableChatAuditLog, map[string]any{"ts": day, "chat_id": "123456789"}, "a chat turn sent to this deployment in a chat channel on 2026-11-20"},
		{datasubject.TableTaskMessages, map[string]any{"created_at": day, "task_id": T1}, "a message in a task conversation (task " + T1 + ") on 2026-11-20"},
		{datasubject.TableProjectMemoryChunks, map[string]any{"created_at": day, "artifact_id": A1, "task_id": T1}, "long-term memory recorded on 2026-11-20 from file " + A1},
		{datasubject.TableProjectMemoryChunks, map[string]any{"created_at": day, "task_id": T1}, "long-term memory recorded on 2026-11-20 from task " + T1},
		{datasubject.TableArtifacts, map[string]any{"created_at": day, "origin": "upload", "task_id": T1}, "a file in this deployment (upload) on 2026-11-20, for task " + T1},
		{datasubject.TableExtractedDocuments, map[string]any{"extracted_at": day, "source_artifact_id": A1}, "text extracted on 2026-11-20 from file " + A1},
		{datasubject.TableChannelSessions, map[string]any{"created_at": day, "kind": "telegram"}, "the running history of a conversation with this deployment on telegram, since 2026-11-20"},
		{datasubject.TableKnowledgeEntities, map[string]any{"created_at": day}, "an entity extracted from ingested content on 2026-11-20"},
		{datasubject.TableOperatorProfile, map[string]any{"created_at": day}, "the profile this assistant keeps about you, since 2026-11-20"},
		{datasubject.TableUserIdentities, map[string]any{"created_at": day, "channel": "slack"}, "your identity on slack, since 2026-11-20"},
		{datasubject.TableUsers, map[string]any{"created_at": day}, "the name on your account, first taken from your sign-in, since 2026-11-20"},
	}
	for _, c := range cases {
		if got := origin(t, c.table, c.v); got != c.want {
			t.Errorf("%s: %q\n want %q", c.table, got, c.want)
		}
	}
}

func TestOrigin472_EveryTableHasABuilder(t *testing.T) {
	for _, name := range datasubject.LinkableTables() {
		table := datasubject.LinkableTable(name)
		if spec := collectorSpecs[table]; spec.origin == nil {
			t.Errorf("%s has no origin builder", table)
		}
	}
}

func TestOrigin472_NoFreeTextEverReachesAnOrigin(t *testing.T) {
	hostile := []string{"jane-smith", "Jane Smith", "cv-of-jane.pdf"}
	unknownKind := "jane-smith-channel"
	for _, k := range datasubject.KnownChannelKinds {
		if k == unknownKind {
			t.Fatal("test value collides with a known kind")
		}
	}
	for table, spec := range collectorSpecs {
		v := map[string]any{}
		for _, c := range spec.originCols {
			v[c] = "jane-smith"
		}
		v["chat_id"] = "api:jane-smith-bot/1.0"
		v["kind"], v["channel"], v["origin"] = unknownKind, unknownKind, unknownKind
		for _, withIDs := range []bool{true, false} {
			got := spec.origin(originValues(v), withIDs)
			for _, h := range append(hostile, unknownKind, "jane-smith-bot") {
				if strings.Contains(strings.ToLower(got), strings.ToLower(h)) {
					t.Errorf("%s (ids %v): origin %q carries %q", table, withIDs, got, h)
				}
			}
		}
	}
}

func TestOrigin472_AnIDNotInVornikShapeIsLeftOut(t *testing.T) {
	for _, bad := range []string{"jane-smith", "task_20261120093000_0123456789ABCDEF", "task_1", "../etc/passwd"} {
		got := origin(t, datasubject.TableArtifacts, map[string]any{"created_at": day, "origin": "upload", "task_id": bad})
		if got != "a file in this deployment (upload) on 2026-11-20" {
			t.Errorf("task_id %q: origin %q", bad, got)
		}
	}
}

func TestOrigin472_ASharedRowCarriesNoID(t *testing.T) {
	v := map[string]any{"created_at": day, "extracted_at": day, "ts": day, "task_id": T1, "artifact_id": A1,
		"source_artifact_id": A1, "origin": "upload", "chat_id": "123", "kind": "slack", "channel": "slack"}
	for table, spec := range collectorSpecs {
		got := spec.origin(originValues(v), false)
		if strings.Contains(got, T1) || strings.Contains(got, A1) {
			t.Errorf("%s: a shared row's origin %q names an id", table, got)
		}
		if !strings.Contains(got, "2026-11-20") {
			t.Errorf("%s: a shared row's origin %q lost its date", table, got)
		}
	}
}

func TestOrigin472_TranscriptOriginsAreNotInTheSecondPerson(t *testing.T) {
	for _, table := range []datasubject.LinkableTable{datasubject.TableChatAuditLog, datasubject.TableTaskMessages, datasubject.TableChannelSessions} {
		got := origin(t, table, map[string]any{"ts": day, "created_at": day, "chat_id": "api:x", "kind": "email", "task_id": "t"})
		if strings.Contains(" "+got+" ", " you ") {
			t.Errorf("%s: %q says \"you\": the subject may be a third party", table, got)
		}
	}
}

func TestOrigin472_AnEmptyColumnIsLeftOut(t *testing.T) {
	if got := origin(t, datasubject.TableArtifacts, map[string]any{"created_at": nil, "origin": "", "task_id": ""}); got != "a file in this deployment" {
		t.Errorf("artifact with no columns: %q", got)
	}
	if got := origin(t, datasubject.TableChatAuditLog, map[string]any{"ts": "2026-11-20 09:30:00+00:00", "chat_id": ""}); got != "a chat turn sent to this deployment on 2026-11-20" {
		t.Errorf("a text timestamp (SQLite) and no chat id: %q", got)
	}
}

// Release audit 2026-11-29 (review 5364 F7): vornikID is GenerateID's
// format; a change to GenerateID that this pattern no longer matches would
// drop every id from every origin silently.
func TestOrigin472_VornikIDMatchesGenerateID(t *testing.T) {
	for _, prefix := range []string{"task", "artifact"} {
		if id := persistence.GenerateID(prefix); !vornikID.MatchString(id) {
			t.Errorf("GenerateID(%q) = %q does not match vornikID %s", prefix, id, vornikID)
		}
	}
}

func TestLinkTime_EitherDriversValue(t *testing.T) {
	want := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	for _, v := range []any{want, "2026-11-20 09:30:00", []byte("2026-11-20T09:30:00Z")} {
		if got := linkTime(v); !got.Equal(want) {
			t.Errorf("linkTime(%#v) = %v, want %v", v, got, want)
		}
	}
	if !linkTime(nil).IsZero() || !linkTime("not a time").IsZero() {
		t.Error("an empty or unreadable value must be the zero time")
	}
}
