package memory

// LAW: every statement that deletes memory (chunks, knowledge graph, parked
// copies) is on the list below, with who chooses what goes. Where a rule chooses,
// the function that builds the condition names the Art 18 predicate. Where a
// person chooses, the reason says how a restriction is asked about.
//
// GitHub #1494: until 2026-12-26 four such deleters removed records under a
// restriction, and only reading every DELETE found them.
//
// see LLD § https://docs.vornik.io §4.34

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// memoryDeleter says who chooses what a function deletes. With rule set, a
// condition chooses, and the function must name one of restrictionGuards.
type memoryDeleter struct {
	rule    bool
	deletes int // how many DELETE statements; 0 means one
	why     string
}

// memoryDeleters is every function that deletes memory by name, and every one
// whose DELETE takes its table from a variable. Key: "<path>:<func>", "<path>:<Type>.<method>".
var memoryDeleters = map[string]memoryDeleter{
	// A condition chooses: a record under a restriction stays.
	"internal/cli/memory.go:moveChunks":                                                               {rule: true, why: "duplicates at the destination"},
	"internal/graphsweep/graphsweep.go:PurgeQuarantined":                                              {rule: true, deletes: 2, why: "parked graph rows past their time"},
	"internal/persistence/postgres/erasure_derived_repository.go:ErasureDerivedRepository.pruneBatch": {rule: true, why: "entities without evidence"},
	"internal/retention/retention.go:Sweeper.pruneChunkBatch":                                         {rule: true, why: "chunks past their time"},

	// A person chooses, and is asked first when records are under a restriction.
	"internal/memory/repository_correct.go:deleteEvictedChunks":          {why: "HardEvict counts restricted chunks and refuses without a confirmation"},
	"internal/cli/memory_wipe.go:runMemoryWipe":                          {deletes: 4, why: "refuses without --confirm-restricted"},
	"internal/persistence/project_data_cleanup.go:ProjectDataStatements": {deletes: 2, why: "project deletion: DeleteProjectData counts and refuses without a confirmation"},

	// The person asked for the erasure (Art 17).
	"internal/memory/repository.go:Repository.DeleteByArtifact":                                                         {why: "erasure of a file, and the undo of a failed chat note"},
	"internal/memory/repository.go:Repository.DeleteByExtractedDocument":                                                {why: "erasure of a document"},
	"internal/persistence/postgres/erasure_derived_repository.go:ErasureDerivedRepository.DeleteQuarantinedForArtifact": {why: "erasure of a file"},
	"internal/persistence/subjectstore/repository.go:Repository.deleteRowAndGraph":                                      {why: "erasure of a linked record"},

	// Only what hung on chunks that one of the others deletes.
	"internal/graphsweep/graphsweep.go:Sweep":                                                           {deletes: 2, why: "graph rows whose last chunk went"},
	"internal/graphsweep/graphsweep.go:DeleteQuarantinedForChunks":                                      {why: "parked copies of those chunks"},
	"internal/persistence/postgres/entity_mention_repository.go:EntityMentionRepository.DeleteForChunk": {why: "mentions of one chunk; no caller outside tests"},
	"internal/persistence/sqlite/entity_mention_repository.go:EntityMentionRepository.DeleteForChunk":   {why: "mentions of one chunk; no caller outside tests"},

	// Not a person's memory.
	"internal/membench/clear.go:clearOnce":                 {deletes: 4, why: "the benchmark's own project"},
	"internal/persistence/migrations.go:DefaultMigrations": {why: "a migration that removed relations of an entity with itself"},

	// The table comes from a variable. A call that hands one of them a memory
	// table by name counts as a deleter of its own (deletersByTable).
	"internal/cli/secrets_scan_targets.go:rekeyPromptBody":                       {why: "the two prompt stores"},
	"internal/persistence/run_tables.go:RunTable.DeleteForProject":               {why: "RunTables, with project deletion"},
	"internal/persistence/sqlite_cascade.go:sqliteDeleteCascading":               {why: "the table its caller names"},
	"internal/persistence/sqlite_cascade.go:sqliteApplyEdges":                    {why: "children, as the foreign keys say"},
	"internal/persistence/subjectstore/person_records.go:personDelete.chatNotes": {why: "a person's chat subscriptions"},
	"internal/retention/retention.go:Sweeper.pruneExecutionOrphans":              {why: "the table its caller names"},
	"internal/retention/retention.go:Sweeper.pruneGlobalByThreshold":             {why: "the table its caller names"},
	"internal/retention/retention.go:Sweeper.pruneOlderThan":                     {why: "the table its caller names"},
	"internal/retention/retention.go:Sweeper.run":                                {why: "RunTables"},
}

// deletersByTable delete from the table that a string argument names.
var deletersByTable = []string{"pruneExecutionOrphans", "pruneGlobalByThreshold", "pruneOlderThan", "inPortions", "SQLiteDeleteCascadingTx"}

var (
	memoryTables = `(project_memory_chunks|knowledge_entities|knowledge_edges|entity_mentions|project_memory_quarantine|memory_quarantine)`
	memoryTable  = regexp.MustCompile(`^` + memoryTables + `$`)
	memoryDelete = regexp.MustCompile(`(?i)\b(DELETE\s+FROM|TRUNCATE)\s+(TABLE\s+|ONLY\s+)?(public\.)?` + memoryTables + `\b`)
	// openDelete is a DELETE whose table comes from a variable.
	openDelete = regexp.MustCompile(`\bDELETE\s+FROM\s+(%[sv]|%\[\d+\][sv]|$)`)
)

// restrictionGuards are the names that leave restricted records out.
var restrictionGuards = []string{"ChunkNotRestrictedSQL", "EntityNotRestrictedSQL", "LinkedRowNotRestrictedSQL", "UnlessRestrictedSQL", "EntityFree", "EdgeFree", "chunkFree"}

func TestLaw1494_EveryDeleterOfMemoryIsDecided(t *testing.T) {
	root := repoRoot(t)
	files := 0
	deletes, guarded := map[string]int{}, map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if repowalk.SkipDir(base, path, d.Name(), "testdata", "repotest", "sqlitetest") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			files++
			for name, n := range declarations(f) {
				key := filepath.ToSlash(rel) + ":" + name
				if d := memoryDeletes(n); d > 0 {
					deletes[key] = d
				}
				if names(n, restrictionGuards...) {
					guarded[key] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for key, n := range deletes {
		d, ok := memoryDeleters[key]
		if want := max(d.deletes, 1); !ok || n != want {
			t.Errorf("%s has %d statements that delete memory, or a table it takes from a variable; on the list: %v. Decide whether a record under a restriction may go", key, n, ok)
		}
	}
	rules := 0
	for key, d := range memoryDeleters {
		path, _, _ := strings.Cut(key, ":")
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			continue // not in this edition
		}
		if deletes[key] == 0 {
			t.Errorf("%s is on the list and deletes nothing: remove it", key)
		}
		if d.why == "" {
			t.Errorf("%s has no reason", key)
		}
		if !d.rule {
			continue
		}
		rules++
		if !guarded[key] {
			t.Errorf("%s: a rule chooses what goes, and it does not leave out records under a restriction", key)
		}
	}
	t.Logf("files read: %d; deleters: %d; by a rule, with the predicate: %d", files, len(deletes), rules)
	if files < 500 || len(deletes) < 10 {
		t.Fatalf("read %d files and found %d deleters: the scan is broken", files, len(deletes))
	}
}

// declarations returns the file's functions, and its variables and constants,
// by name; a method as Type.Name.
func declarations(f *ast.File) map[string]ast.Node {
	out := map[string]ast.Node{}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			out[funcKey(d)] = d
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					out[v.Names[0].Name] = v
				}
			}
		}
	}
	return out
}

// funcKey is the function's name, with the receiver's type for a method.
func funcKey(d *ast.FuncDecl) string {
	if d.Recv == nil {
		return d.Name.Name
	}
	typ := d.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + d.Name.Name
	}
	return d.Name.Name
}

func memoryDeletes(n ast.Node) (count int) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			count += len(memoryDelete.FindAllString(text(x), -1)) + len(openDelete.FindAllString(text(x), -1))
		case *ast.CallExpr:
			if !names(x.Fun, deletersByTable...) {
				break
			}
			for _, arg := range x.Args {
				if memoryTable.MatchString(text(arg)) {
					count++
				}
			}
		}
		return true
	})
	return count
}

// text is the value of a string literal, or "".
func text(n ast.Node) string {
	if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if s, err := strconv.Unquote(lit.Value); err == nil {
			return s
		}
	}
	return ""
}

func names(n ast.Node, want ...string) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && slices.Contains(want, id.Name) {
			found = true
		}
		return !found
	})
	return found
}

// TestLaw1494_SeesEachShape: a law that misses a shape passes over nothing.
func TestLaw1494_SeesEachShape(t *testing.T) {
	for src, want := range map[string]bool{
		"`DELETE FROM project_memory_chunks WHERE id = $1`":         true,
		"`\n\t\tdelete from\n knowledge_entities ke WHERE x`":       true,
		`"DELETE FROM " + table + " WHERE id = $1"`:                 true,
		"fmt.Sprintf(`DELETE FROM %s WHERE %s = $1`, table, idCol)": true,
		`"TRUNCATE TABLE knowledge_edges"`:                          true,
		`s.pruneOlderThan(ctx, "project_memory_chunks", "ts")`:      true,
		`s.pruneOlderThan(ctx, "chat_audit_log", "ts")`:             false,
		`"DELETE FROM memory_retrieval_audit WHERE id = $1"`:        false,
		`"project_cleanup: delete from %s: %w"`:                     false,
		`"SELECT id FROM project_memory_chunks"`:                    false,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() { _ = "+src+" }", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := memoryDeletes(f.Decls[0]) == 1; got != want {
			t.Errorf("memoryDeletes(%s) finds one: %v, want %v", src, got, want)
		}
	}
}
