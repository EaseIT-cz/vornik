//go:build integration

package memory_test

import (
	"context"
	"fmt"
	"testing"

	"vornik.io/vornik/internal/memory"
)

// GitHub #1595: PostgreSQL picks the rows a sweep looks at. It must pick what
// ScanTextDamage calls damaged, byte by byte, and no other.
func TestIntegration_SweepTextDamage_FindsEveryControlByte(t *testing.T) {
	db := openIngestRecallDB(t)
	ctx := context.Background()
	before, err := memory.SweepTextDamage(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const project = "p1595"
	seed := func(name, text string) {
		id := "c1595-" + name
		seedAuthorChunk(t, db, id, project, "a1595-"+name, "")
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM project_memory_chunks WHERE id = $1`, id) })
		if _, err := db.Exec(`UPDATE project_memory_chunks SET content = $2 WHERE id = $1`, id, text); err != nil {
			t.Fatal(err)
		}
	}
	damaged, chunks := 0, 0
	for b := 1; b < 0x20; b++ {
		text := fmt.Sprintf("a line\nand %cthis", rune(b))
		if memory.ScanTextDamage(text).Damaged() {
			damaged++
		}
		seed(fmt.Sprintf("%02x", b), text)
		chunks++
	}
	for name, text := range map[string]string{"plain": "plain", "del": "a\x7fb", "c1": "a\u0085b", "cz": "Příliš žluťoučký", "fffd": "a \uFFFD b"} {
		seed(name, text)
		chunks++
	}
	after, err := memory.SweepTextDamage(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if damaged != 27 || after.Damaged-before.Damaged != damaged || after.Live-before.Live != damaged {
		t.Errorf("found %d damaged, %d live; want %d (27)", after.Damaged-before.Damaged, after.Live-before.Live, damaged)
	}
	if after.FFFD-before.FFFD != 1 || after.Examined-before.Examined != chunks || after.Examined != after.Total {
		t.Errorf("U+FFFD %d, want 1; examined %d of %d more, want %d", after.FFFD-before.FFFD, after.Examined-before.Examined, after.Total-before.Total, chunks)
	}
}
