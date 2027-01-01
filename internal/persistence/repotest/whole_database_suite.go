package repotest

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// wholeDatabase is every row of every table as text, with how often it occurs.
type wholeDatabase map[string]map[string]int

func (f *wipeFixture) wholeDatabase() wholeDatabase {
	f.t.Helper()
	out := wholeDatabase{}
	for _, tb := range sortedKeys(f.cat.tables) {
		out[tb] = map[string]int{}
		rows, err := f.db.QueryContext(f.ctx, `SELECT * FROM `+tb)
		if err != nil {
			f.t.Fatalf("read %s: %v", tb, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			f.t.Fatal(err)
		}
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				f.t.Fatalf("read %s: %v", tb, err)
			}
			var b strings.Builder
			for i, v := range vals {
				if raw, ok := v.([]byte); ok {
					v = string(raw)
				}
				fmt.Fprintf(&b, "%s=%v ", cols[i], v)
			}
			out[tb][b.String()]++
		}
		if err := rows.Err(); err != nil {
			f.t.Fatalf("read %s: %v", tb, err)
		}
		_ = rows.Close()
	}
	return out
}

// verifyOnlyTouched compares every row of every table: a row that is gone or
// changed must name project or one of the rows seeded for it. Tables in shared
// hold content that belongs to no project.
func (f *wipeFixture) verifyOnlyTouched(before wholeDatabase, project string, shared ...string) (touched int) {
	f.t.Helper()
	marks := []string{project}
	for _, row := range f.seeded[project] {
		if id := fmt.Sprint(row["id"]); len(id) > 8 {
			marks = append(marks, id)
		}
	}
	after := f.wholeDatabase()
	examined := 0
	for tb, rows := range before {
		for row, n := range rows {
			examined += n
			if after[tb][row] >= n {
				continue
			}
			touched++
			mine := false
			for _, m := range append(marks, shared...) {
				mine = mine || strings.Contains(tb+" "+row, m)
			}
			if !mine {
				f.t.Errorf("%s: a row that does not belong to %s was deleted or changed: %s", tb, project, row)
			}
		}
	}
	f.t.Logf("whole database (%s): %d rows of %d tables compared, %d deleted or changed", driverName(f.postgres), examined, len(before), touched)
	return touched
}

// RunRetentionWholeDatabaseSuite sweeps one of two equal projects ten years
// later, every horizon passed, and compares every row of every table: nothing of
// the other project may be deleted or changed (GitHub #1494, 2026-12-26).
func RunRetentionWholeDatabaseSuite(t *testing.T, db *sql.DB, deleter persistence.ProjectDataDeleter, postgres bool) {
	t.Helper()
	f := newWipeFixture(t, db, postgres)
	swept, other := uniqueID("sweep-one"), uniqueID("sweep-other")
	sweeper := retention.New(db, zerolog.Nop(), retention.WithClock(func() time.Time { return time.Now().AddDate(10, 0, 0) }))
	horizons := retention.Policy{TaskMessagesDays: 7}
	if postgres { // SQLite keeps memory chunks and says so
		horizons.MemoryChunksDays = 7
	}
	policy := retention.Resolve(swept, horizons, retention.Policy{})
	// What other tests left without an owner goes first.
	if _, err := sweeper.Sweep(f.ctx, policy); err != nil {
		t.Fatalf("sweep before seeding: %v", err)
	}
	t.Cleanup(func() {
		for _, p := range []string{swept, other} {
			if _, err := deleter.DeleteProjectData(context.Background(), p, time.Time{}); err != nil {
				t.Errorf("cleanup: DeleteProjectData(%s): %v", p, err)
			}
		}
		f.cleanupKept(swept, other)
	})
	for _, p := range []string{swept, other} {
		f.seedProject(p)
		for _, tb := range []string{"tasks", "executions"} {
			if _, err := db.ExecContext(f.ctx, `UPDATE `+tb+` SET status = 'COMPLETED' WHERE project_id = $1`, p); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(f.ctx, `UPDATE artifacts SET storage_path = $1 WHERE project_id = $2`, "/nowhere/"+p, p); err != nil {
			t.Fatal(err)
		}
	}
	before := f.wholeDatabase()
	counts, err := sweeper.Sweep(f.ctx, policy)
	if err != nil {
		t.Fatalf("Sweep(%s): %v", swept, err)
	}
	if n := f.verifyOnlyTouched(before, swept, "step_prompts ", "chat_system_prompts "); n == 0 || counts.Tasks == 0 || (postgres && counts.MemoryChunks == 0) {
		t.Errorf("the sweep did nothing: %d rows, %+v", n, counts)
	}
	if n := f.count(`SELECT count(*) FROM tasks WHERE project_id = $1`, swept); n != 0 {
		t.Errorf("%d ended tasks of the swept project remain", n)
	}
}
