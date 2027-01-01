//go:build e2e_ui

package ui

import (
	"database/sql"
	"strings"
	"testing"

	_ "github.com/lib/pq"

	"vornik.io/vornik/test/e2e/testbed"
)

// TestEveryPageOfMemory opens the pages of the memory with something in it, on
// PostgreSQL. The other sweeps run on SQLite, which has no memory, so no test
// had opened these: the names of the pipeline lay over each other, and the map
// of a large project was empty (GitHub #1580, #1581, seen in a demo).
func TestEveryPageOfMemory(t *testing.T) {
	server := testbed.Postgres(t)
	w := testbed.Start(t, testbed.Options{Enterprise: testbed.HasEnterprise(), Config: func(c string) string {
		off := "  enabled: false # SQLite has no memory: internal/memory/repository.go\n"
		if !strings.Contains(c, off) {
			panic("the testbed's configuration has no memory to switch on")
		}
		return server.Config(strings.Replace(c, off, "  enabled: true\n  embedding_endpoint: \"http://127.0.0.1:9\"\n  embedding_model: \"e2e-embed\"\n  embedding_dimension: 1024\n", 1))
	}})
	w.UsePostgres(server)
	db, err := sql.Open("postgres", server.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`
		INSERT INTO project_memory_chunks (id, project_id, source_name, chunk_index, content, content_hash, content_class, embedding, lifecycle_state, validation_status)
		SELECT 'note-' || n, $1, 'opening-hours-' || n || '.md', 0, repeat('The shop opens at nine. ', n), md5('note' || n), 'research',
		       (SELECT array_agg(random()) FROM generate_series(1, 1024) WHERE n > 0)::vector, 'published', 'verified'
		FROM generate_series(1, 40) n`, testbed.Shop); err != nil {
		t.Fatal(err)
	}
	p := w.SignIn(t, testbed.Administrator)
	home := "/ui/memory/" + testbed.Shop
	for _, width := range []int{desktop, phone} {
		b := open(t, w, p, width)
		for _, path := range []string{"/ui/memory", home, home + "?tab=search", home + "?tab=health", home + "?tab=operate", home + "/entities"} {
			b.visit(path)
			b.clean(path)
			faults := js[[]string](b, checkPage)
			if width == phone {
				faults = append(faults, b.phoneFaults(path)...)
			}
			for _, f := range faults {
				t.Errorf("%s (%d px): %s", path, width, f)
			}
		}
		b.visit(home + "?tab=search")
		if n := js[int](b, "new Set([...document.querySelectorAll('#vec-scatter circle[id^=vec-n-]')].map(c => c.getAttribute('cx') + ' ' + c.getAttribute('cy'))).size"); n < 35 {
			t.Errorf("%d px: the map draws 40 notes at %d places", width, n)
		}
		if n := js[int](b, "[...document.querySelectorAll('#pipe-flow .pipe-gate')].filter(g => g.checkVisibility()).length"); n != 8 {
			t.Errorf("%d px: the pipeline shows %d of 8 gates", width, n)
		}
	}
}
