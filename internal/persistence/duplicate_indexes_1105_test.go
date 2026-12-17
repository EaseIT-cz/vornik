package persistence

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// GitHub #1105 (project-rag-memory-design.md, amendment 2026-12-16): a
// production database built through both Postgres schema sources carried
// project_memory_chunks' (project_id) and UNIQUE (project_id, content_hash)
// indexes twice, once under the deployments/postgres/schema/001_initial.sql
// name and once under the migration-7 name, so every write maintained both.
//
// This test replays the two sources the way a database meets them (the
// bootstrap file first, then every migration's Up in order) as a catalogue of
// index definitions, and refuses two live indexes with one definition on one
// table: same uniqueness, access method, key list, INCLUDE, WITH and
// predicate. Before migration 279 and the 001_initial.sql rename it names
// four pairs; after, none. Its denominator is every CREATE INDEX in the two
// sources: each must be modelled, or built by EXECUTE from a string (logged,
// not compared), so a parser that stops reading a form fails here instead of
// passing on a shrunken catalogue.
func TestSchema_NoDuplicateIndexDefinitions_1105(t *testing.T) {
	cat := replaySchema(t, 0, "")
	if len(cat.unmodelled) > 0 {
		t.Fatalf("%d CREATE INDEX statements the model cannot read (extend it): %q", len(cat.unmodelled), cat.unmodelled)
	}
	if cat.created == 0 || len(cat.live) == 0 {
		t.Fatalf("replay modelled %d CREATE INDEX, %d live; the parser has stopped seeing them", cat.created, len(cat.live))
	}
	dups := reportDuplicates(t, cat)
	t.Logf("modelled %d CREATE INDEX statements (%d built by EXECUTE, not compared); %d live indexes, %d duplicate definitions",
		cat.created, cat.dynamic, len(cat.live), dups)
}

// A database bootstrapped from the pre-rename 001_initial.sql (production,
// CI) meets the old names first and is repaired only by migration 279; the
// rename alone does nothing for it. This replays that sequence, 279
// included, so removing or weakening a 279 drop fails here.
func TestSchema_NoDuplicateIndexesOnPreRenameDatabase_1105(t *testing.T) {
	cat := replaySchema(t, 0, preRename001)
	for _, name := range []string{"idx_memory_project", "idx_memory_hash", "idx_memory_tsv", "idx_extdoc_source"} {
		if cat.live[name] == "" {
			t.Errorf("kept index %s is gone after the replay", name)
		}
	}
	dups := reportDuplicates(t, cat)
	t.Logf("pre-rename bootstrap then every migration: %d live indexes, %d duplicate definitions", len(cat.live), dups)
}

// reportDuplicates fails t for each definition two live indexes share and
// returns how many there were.
func reportDuplicates(t *testing.T, cat *indexCatalogue) int {
	t.Helper()
	byDef := map[string][]string{}
	for name, def := range cat.live {
		byDef[def] = append(byDef[def], name)
	}
	dups := 0
	for def, names := range byDef {
		if len(names) > 1 {
			sort.Strings(names)
			dups++
			t.Errorf("indexes %v share one definition: %s", names, def)
		}
	}
	return dups
}

// replaySchema replays seed, then 001_initial.sql, then every migration's Up
// whose version is below before (0: all of them).
func replaySchema(t *testing.T, before int, seed string) *indexCatalogue {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "deployments", "postgres", "schema", "001_initial.sql"))
	if err != nil {
		t.Fatalf("read 001_initial.sql: %v", err)
	}
	cat := newIndexCatalogue()
	cat.apply(seed)
	cat.apply(string(raw))
	for _, m := range DefaultMigrations {
		if before == 0 || m.Version < before {
			cat.apply(m.Up)
		}
	}
	return cat
}

// indexCatalogue models the indexes a sequence of SQL texts leaves behind.
type indexCatalogue struct {
	live       map[string]string // live index name -> normalised definition
	ever       map[string]string // every name ever created -> its first definition
	created    int               // CREATE INDEX statements modelled
	dynamic    int               // CREATE INDEX built by EXECUTE from a string
	unmodelled []string          // CREATE INDEX statements the model cannot read
}

func newIndexCatalogue() *indexCatalogue {
	return &indexCatalogue{live: map[string]string{}, ever: map[string]string{}}
}

var (
	reAnyCreateIndex = regexp.MustCompile(`(?is)\bCREATE\s+(?:UNIQUE\s+)?INDEX\b`)
	reDynamicCreate  = regexp.MustCompile(`(?is)EXECUTE\s+'\s*CREATE\s+(?:UNIQUE\s+)?INDEX\b`)
	reCreateIndex    = regexp.MustCompile(`(?is)CREATE\s+(UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s+ON\s+(?:ONLY\s+)?(\w+)\s*(?:USING\s+(\w+)\s*)?\(`)
	// What may follow the key list, in Postgres's order. Anything else
	// (or WHERE inside another clause) is unmodelled, not guessed at.
	reIndexTrailer = regexp.MustCompile(`(?is)^\s*(INCLUDE\s*\([^()]*\))?\s*(WITH\s*\([^()]*\))?\s*(?:TABLESPACE\s+\w+)?\s*(?:WHERE\s+(.+?))?\s*$`)
	reDropIndex    = regexp.MustCompile(`(?is)DROP\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+EXISTS\s+)?(\w+)`)
	reRenameIndex  = regexp.MustCompile(`(?is)ALTER\s+INDEX\s+(?:IF\s+EXISTS\s+)?(\w+)\s+RENAME\s+TO\s+(\w+)`)
	reDropTable    = regexp.MustCompile(`(?is)DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(\w+)`)
	reAlterTable   = regexp.MustCompile(`(?is)ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(\w+)`)
	reDropColumn   = regexp.MustCompile(`(?is)DROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?(\w+)`)
	reSpace        = regexp.MustCompile(`\s+`)
	reLineComment  = regexp.MustCompile(`--[^\n]*`)
)

// apply replays one SQL text's index-relevant statements in order. It is a
// model, not a parser: CREATE INDEX, DROP INDEX, ALTER INDEX ... RENAME,
// DROP TABLE and ALTER TABLE ... DROP COLUMN (which drops the indexes whose
// definition names the column). Conditional DO blocks count as taken; two
// sources that create one index under one name collapse, as IF NOT EXISTS
// does.
func (c *indexCatalogue) apply(sql string) {
	sql = reLineComment.ReplaceAllString(sql, "")
	for _, stmt := range strings.Split(sql, ";") {
		c.applyStatement(stmt)
	}
}

// parseCreateIndex reads one CREATE INDEX statement. ok is false when the
// statement holds none; def is empty when the model cannot read it.
func parseCreateIndex(stmt string) (name, def string, ok bool) {
	if !reAnyCreateIndex.MatchString(stmt) {
		return "", "", false
	}
	m := reCreateIndex.FindStringSubmatchIndex(stmt)
	if m == nil {
		return "", "", true
	}
	name = strings.ToLower(stmt[m[4]:m[5]])
	table := strings.ToLower(stmt[m[6]:m[7]])
	method := "btree"
	if m[8] >= 0 {
		method = strings.ToLower(stmt[m[8]:m[9]])
	}
	keys, rest := balancedParens(stmt[m[1]-1:])
	tr := reIndexTrailer.FindStringSubmatch(rest)
	if tr == nil {
		return name, "", true
	}
	def = table + " " + method + " (" + normSQL(keys) + ")"
	if m[2] >= 0 {
		def = "UNIQUE " + def
	}
	for _, clause := range tr[1:3] {
		if clause != "" {
			def += " " + normSQL(clause)
		}
	}
	if tr[3] != "" {
		def += " WHERE " + normSQL(tr[3])
	}
	return name, def, true
}

func (c *indexCatalogue) applyStatement(stmt string) {
	if name, def, ok := parseCreateIndex(stmt); ok {
		switch {
		case reDynamicCreate.MatchString(stmt):
			c.dynamic++
		case def == "":
			c.unmodelled = append(c.unmodelled, normSQL(stmt))
		default:
			c.created++
			if _, seen := c.live[name]; !seen {
				c.live[name] = def
			}
			if _, seen := c.ever[name]; !seen {
				c.ever[name] = def
			}
		}
		return
	}
	for _, m := range reDropIndex.FindAllStringSubmatch(stmt, -1) {
		delete(c.live, strings.ToLower(m[1]))
	}
	for _, m := range reRenameIndex.FindAllStringSubmatch(stmt, -1) {
		from, to := strings.ToLower(m[1]), strings.ToLower(m[2])
		if def, ok := c.live[from]; ok {
			delete(c.live, from)
			c.live[to] = def
		}
	}
	for _, m := range reDropTable.FindAllStringSubmatch(stmt, -1) {
		table := strings.ToLower(m[1])
		for name, def := range c.live {
			if strings.HasPrefix(strings.TrimPrefix(def, "UNIQUE "), table+" ") {
				delete(c.live, name)
			}
		}
	}
	if t := reAlterTable.FindStringSubmatch(stmt); t != nil {
		table := strings.ToLower(t[1])
		for _, m := range reDropColumn.FindAllStringSubmatch(stmt, -1) {
			col := regexp.MustCompile(`\b` + regexp.QuoteMeta(strings.ToLower(m[1])) + `\b`)
			for name, def := range c.live {
				if strings.HasPrefix(strings.TrimPrefix(def, "UNIQUE "), table+" ") && col.MatchString(def[len(table)+1:]) {
					delete(c.live, name)
				}
			}
		}
	}
}

// balancedParens returns the text inside the parenthesis s opens with, and
// what follows its close.
func balancedParens(s string) (inside, rest string) {
	depth := 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[1:i], s[i+1:]
			}
		}
	}
	return s, ""
}

func normSQL(s string) string {
	s = strings.ToLower(strings.TrimSpace(reSpace.ReplaceAllString(s, " ")))
	s = strings.ReplaceAll(s, "( ", "(")
	s = strings.ReplaceAll(s, " )", ")")
	s = strings.ReplaceAll(s, " ,", ",")
	s = strings.ReplaceAll(s, ", ", ",")
	return s
}

func TestIndexCatalogue_Model_1105(t *testing.T) {
	c := newIndexCatalogue()
	c.apply(`CREATE INDEX IF NOT EXISTS a ON t (x);
CREATE UNIQUE INDEX b ON t USING btree (x, y) WHERE z IS NOT NULL;
CREATE INDEX c ON t USING GIN (tsv);
CREATE INDEX d ON u (COALESCE(p, q));
CREATE INDEX e ON t USING hnsw (v vector_cosine_ops) WITH (m = 16);
CREATE INDEX f ON t (x) INCLUDE (y) WHERE x > 0;
DO $$ BEGIN EXECUTE 'CREATE INDEX g ' || 'ON t (x)'; END $$;
CREATE INDEX h ON t (x) NULLS NOT DISTINCT WHERE x > 0;`)
	want := map[string]string{
		"b": "UNIQUE t btree (x,y) WHERE z is not null",
		"d": "u btree (coalesce(p,q))",
		"e": "t hnsw (v vector_cosine_ops) with (m = 16)",
		"f": "t btree (x) include (y) WHERE x > 0",
	}
	for name, w := range want {
		if got := c.live[name]; got != w {
			t.Errorf("%s = %q, want %q", name, got, w)
		}
	}
	if c.dynamic != 1 || c.live["g"] != "" {
		t.Errorf("EXECUTE-built g: dynamic = %d, live = %q; want counted, not modelled", c.dynamic, c.live["g"])
	}
	if len(c.unmodelled) != 1 || !strings.Contains(c.unmodelled[0], "nulls not distinct") {
		t.Errorf("unmodelled = %q; want the unknown clause on h refused, not guessed", c.unmodelled)
	}
	if c.created != 6 {
		t.Errorf("created = %d, want 6", c.created)
	}
	c.apply(`ALTER TABLE t DROP COLUMN IF EXISTS tsv; DROP INDEX IF EXISTS a; ALTER INDEX b RENAME TO b2; DROP TABLE u;`)
	if _, ok := c.live["c"]; ok {
		t.Error("dropping column tsv kept index c")
	}
	if _, ok := c.live["a"]; ok {
		t.Error("DROP INDEX kept a")
	}
	if _, ok := c.live["b2"]; !ok {
		t.Error("rename lost b")
	}
	if _, ok := c.live["d"]; ok {
		t.Error("DROP TABLE kept d")
	}
	if c.ever["a"] == "" {
		t.Error("ever lost dropped a")
	}
}

// preRename001 is the project_memory_chunks index statements
// 001_initial.sql carried before #1105 renamed them (lines 486-488 before
// the rename). Databases bootstrapped from it hold these names. The fourth
// renamed index, idx_memory_chunks_embedding, is left out: both sources
// create the hnsw index only while the embedding column is absent, so a
// real database holds one of the two names, and 279 keeps it.
const preRename001 = `
CREATE INDEX IF NOT EXISTS idx_memory_chunks_project ON project_memory_chunks (project_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_chunks_hash ON project_memory_chunks (project_id, content_hash);
CREATE INDEX IF NOT EXISTS idx_memory_chunks_tsv ON project_memory_chunks USING GIN (tsv);
`

var reGuardedDrop = regexp.MustCompile(`indexname = '(\w+)'\) THEN\s+DROP INDEX IF EXISTS (\w+);`)

// Migration 279 drops a twin only while the index it keeps exists, so a
// database that somehow lacks the kept name keeps its only copy (and the
// unique (project_id, content_hash) that ON CONFLICT infers). The pairs are
// read from Up, not restated, and each pair must have one definition in the
// replay of every source a database meets before 279 (the pre-rename
// 001_initial.sql included): a pair naming two different indexes fails.
func TestMigration279_DropsGuardedByKeptTwin_1105(t *testing.T) {
	var m *Migration
	for i := range DefaultMigrations {
		if DefaultMigrations[i].Version == 279 {
			m = &DefaultMigrations[i]
		}
	}
	if m == nil || m.Name != "drop_duplicate_indexes" {
		t.Fatalf("migration 279 drop_duplicate_indexes missing: %+v", m)
	}
	pairs := reGuardedDrop.FindAllStringSubmatch(m.Up, -1)
	if n := len(reDropIndex.FindAllString(m.Up, -1)); n == 0 || n != len(pairs) {
		t.Errorf("Up drops %d indexes, %d of them guarded by a kept twin; want all guarded", n, len(pairs))
	}
	cat := replaySchema(t, 279, preRename001)
	for _, p := range pairs {
		keep, drop := p[1], p[2]
		if cat.ever[keep] == "" || cat.ever[keep] != cat.ever[drop] {
			t.Errorf("279 drops %s (%q) guarded by %s (%q); want two indexes with one definition",
				drop, cat.ever[drop], keep, cat.ever[keep])
		}
	}
	// vornikctl doctor checks these names (internal/api/doctor_handlers.go).
	for _, p := range pairs {
		if p[2] == "idx_memory_project" || p[2] == "idx_memory_hash" {
			t.Errorf("279 drops %s, which vornikctl doctor requires", p[2])
		}
	}
	if strings.Contains(strings.ToUpper(m.Up), "CONCURRENTLY") {
		t.Error("applyMigration runs Up in a transaction; CONCURRENTLY would fail")
	}
}
