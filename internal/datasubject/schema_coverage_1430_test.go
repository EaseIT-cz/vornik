package datasubject

import (
	"context"
	"strings"
	"testing"
	"time"
)

// GitHub #1430. The store's side is TestIntegrationErase1430_RowsNoListNamed and
// CheckSchemaDecided in internal/persistence.

// Someone who only wrote a mail has no account, key or task, and can still be
// named in a text held back from memory.
func TestErasePersonRecords_MasksWhereATextNamesThem(t *testing.T) {
	store := &fakeRecords{}
	res := &ErasureResult{}
	(&Executor{Person: store}).erasePersonRecords(context.Background(), PersonScope{}, []string{"Zoë Quill"}, nil, res)
	if store.named != "Zoë's phone, [person removed]" || !res.Complete() {
		t.Errorf("masked to %q, result %+v", store.named, res)
	}
	store.named = ""
	(&Executor{Person: store}).erasePersonRecords(context.Background(), PersonScope{}, nil, nil, res)
	if store.named != "" {
		t.Error("masked without an identifier")
	}
}

// Both reports name each kind of record that is kept, with its tables, and the
// access report names what it does not list.
func TestReportsNameWhatIsKeptAndNotListed(t *testing.T) {
	exp, err := BuildExport(Request{ID: "r", SubjectID: "s", Kind: RequestAccess, State: StateVerified, VerifiedAt: time.Now(), VerifiedBy: "op"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, kept := range map[string]map[string]string{"access": exp.RetainedCategories, "erasure": retainedCategories()} {
		for group, g := range UncoveredGroups {
			for _, table := range g.Tables {
				if !strings.Contains(kept[group], table) {
					t.Errorf("the %s report does not name %s under %q", name, table, group)
				}
			}
		}
		if !strings.Contains(kept["chat_memory_write_audit"], "Art 17(3)(b)") {
			t.Errorf("the %s report gives no ground for chat_memory_write_audit", name)
		}
	}
	all := strings.Join(exp.Limitations, " ")
	for _, want := range []string{"does not list these records", "your sign-in sessions in the browser", "open questions whether to save your note"} {
		if !strings.Contains(all, want) {
			t.Errorf("the access report does not say %q", want)
		}
	}
	if strings.Contains(all, "your reminders") {
		t.Error("the access report lists reminders, and says that it does not")
	}
}
