//go:build integration

package memory_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/memory"
)

// GitHub #1526, found at review: a new version of one file retired the
// memory of other files of the same task. "_" and "%" in the name were
// wildcards, and "notes.md" also matched "notes-security-plan.md", because the
// slot of the suffix took any characters.
func TestSupersedeBySameSource_OnlyTheSameFile(t *testing.T) {
	for _, tc := range []struct {
		name, incoming   string
		retired, survive []string
	}{
		{"wildcards in the name", "my_100%-20261226-aa01.md",
			[]string{"my_100%.md", "my_100%-20261225-bb02.md"},
			[]string{"myX100%-20261225-bb02.md", "my_100 and more-20261225-bb02.md"}},
		{"a longer name", "notes-20261226-aa01.md",
			[]string{"notes.md", "notes-20261225-bb02.md"},
			[]string{"notes-security-plan.md", "notes-20261225-PLAN.md", "notes-20261225-bb02.md.md"}},
		{"characters of a pattern", "a.b(c)[1]+-20261226-aa01.md",
			[]string{"a.b(c)[1]+.md", "a.b(c)[1]+-20261225-bb02.md"},
			[]string{"aXb(c)[1]+-20261225-bb02.md"}},
		{"no extension", `back\slash_`,
			[]string{`back\slash_-20261225-bb02`},
			[]string{`back\slashX-20261225-bb02`, `back\slash_-20261225-bb02.md`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDocFixture(t)
			task := f.project + "-task"
			if _, err := f.db.Exec(`INSERT INTO tasks (id, project_id, status) VALUES ($1, $2, 'COMPLETED')`, task, f.project); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM tasks WHERE id = $1`, task) })
			store := func(id, source string) string {
				a := f.artifact(id, "OUTPUT", "agent", 0)
				f.chunks(a, source, "", "research", "", 1)
				if _, err := f.db.Exec(`UPDATE project_memory_chunks SET task_id = $1 WHERE artifact_id = $2`, task, a); err != nil {
					t.Fatal(err)
				}
				return a
			}
			for i, s := range append(append([]string(nil), tc.retired...), tc.survive...) {
				store(string(rune('a'+i)), s)
			}
			fresh := store("new", tc.incoming)

			n, err := memory.NewRepository(f.db).SupersedeBySameSource(context.Background(), f.project, "research", tc.incoming, task, fresh, "")
			if err != nil {
				t.Fatal(err)
			}
			if n != len(tc.retired) {
				t.Errorf("retired %d chunks, want %d", n, len(tc.retired))
			}
			for _, s := range tc.retired {
				if len(f.live(s)) != 0 {
					t.Errorf("the older version %q is still served", s)
				}
			}
			for _, s := range append(tc.survive, tc.incoming) {
				if len(f.live(s)) == 0 {
					t.Errorf("%q is another file, but its memory was retired", s)
				}
			}
		})
	}
}
