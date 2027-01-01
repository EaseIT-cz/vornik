//go:build integration

package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1435 (found at review, 2026-12-26): a person linked to an extracted
// document lost the row alone. The folder with the text, the memory chunks and
// the graph built from them stayed, and the report said deleted. Observed with
// `vornikctl subject erase`, which is PostgreSQL only, so these tests take the
// command's own steps.

type docErase struct {
	t                          *testing.T
	db                         *sql.DB
	repo                       *postgres.DataSubjectRepository
	root, proj, subj, req, art string
	doc, chunk, entity, folder string
}

func (d *docErase) exec(q string, args ...any) {
	d.t.Helper()
	if _, err := d.db.Exec(q, args...); err != nil {
		d.t.Fatalf("%s: %v", q, err)
	}
}

func (d *docErase) count(q string, args ...any) int {
	d.t.Helper()
	var n int
	if err := d.db.QueryRow(q, args...).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

func (d *docErase) link(table datasubject.LinkableTable, id string) {
	d.t.Helper()
	if err := d.repo.AddLink(context.Background(), d.subj, datasubject.Link{Table: table, RowID: id, ProjectID: d.proj,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		d.t.Fatal(err)
	}
}

func exists1435(path string) bool { _, err := os.Lstat(path); return err == nil }

// folderWith makes an extraction folder with one section.
func folderWith(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "sections"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sections", "s1.md"), []byte("Anna's report"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newDocErase(t *testing.T) *docErase {
	t.Helper()
	db := dbcovOpen(t)
	n := time.Now().UnixNano()
	id := func(k string) string { return fmt.Sprintf("%s-1435-%d", k, n) }
	d := &docErase{t: t, db: db, repo: postgres.NewDataSubjectRepository(db), root: t.TempDir(),
		proj: id("proj"), subj: id("ds"), req: id("req"), art: id("art"), doc: id("doc"), chunk: id("chunk"), entity: id("ent")}
	d.folder = folderWith(t, filepath.Join(d.root, d.proj, "extracted", id("folder"))) // a second extraction keeps the row's id
	d.exec(`INSERT INTO extracted_documents (id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, section_count, extracted_at)
		VALUES ($1, $2, $3, 'pdf', '1', 'application/pdf', $4, 1, now())`, d.doc, d.proj, d.art, d.folder)
	d.exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash, derived_from_extracted_document_id)
		VALUES ($1, $2, 'report.pdf', $3, md5($3), $4)`, d.chunk, d.proj, "Anna's report "+d.chunk, d.doc)
	d.exec(`INSERT INTO knowledge_entities (id, project_id, type, canonical_name) VALUES ($1, $2, 'PERSON', $1), ($3, $2, 'PERSON', $3)`, d.entity, d.proj, d.entity+"-b")
	d.exec(`INSERT INTO entity_mentions (chunk_id, entity_id) VALUES ($1, $2), ($1, $3)`, d.chunk, d.entity, d.entity+"-b")
	d.exec(`INSERT INTO knowledge_edges (id, project_id, from_entity, to_entity, predicate, source_chunks) VALUES ($1, $2, $3, $4, 'knows', $5)`,
		id("edge"), d.proj, d.entity, d.entity+"-b", pq.Array([]string{d.chunk}))
	ctx, now := context.Background(), time.Now().UTC()
	if err := d.repo.CreateSubject(ctx, datasubject.Subject{ID: d.subj, DisplayName: "Anna"}); err != nil {
		t.Fatal(err)
	}
	req := datasubject.Request{ID: d.req, SubjectID: d.subj, Kind: datasubject.RequestErasure,
		State: datasubject.StateOpen, OpenedAt: now, ErasureGround: datasubject.GroundObjection}
	if err := d.repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "test", now); err != nil {
		t.Fatal(err)
	}
	if err := d.repo.SaveRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"knowledge_edges", "knowledge_entities", "project_memory_quarantine", "project_memory_chunks", "extracted_documents", "artifacts"} {
			_, _ = db.Exec(`DELETE FROM `+table+` WHERE project_id = $1`, d.proj)
		}
	})
	return d
}

func (d *docErase) sourceFile() string {
	d.t.Helper()
	file := filepath.Join(d.root, d.proj, "exec", "report.pdf")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("%PDF"), 0o600); err != nil {
		d.t.Fatal(err)
	}
	d.exec(`INSERT INTO artifacts (id, project_id, name, artifact_class, storage_path) VALUES ($1, $2, 'report.pdf', 'INPUT', $3)`, d.art, d.proj, file)
	return file
}

func (d *docErase) deps() *erasureDeps {
	d.t.Helper()
	files, err := artifacts.New(artifacts.WithBasePath(d.root))
	if err != nil {
		d.t.Fatal(err)
	}
	return &erasureDeps{Repo: d.repo, DB: d.db, Cfg: &config.Config{}, Root: d.root, Files: files}
}

// run previews and erases, and checks that both name the same numbers.
func (d *docErase) run() (*datasubject.ErasureResult, error) {
	d.t.Helper()
	ctx := context.Background()
	req, err := d.repo.GetRequest(ctx, d.req)
	if err != nil {
		d.t.Fatal(err)
	}
	plan, err := buildErasurePlan(ctx, d.repo, req)
	if err != nil {
		d.t.Fatal(err)
	}
	preview := previewCascades(ctx, newErasureService(d.deps(), req.ID), plan)
	ex, err := newSubjectExecutor(d.deps(), req.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	res, err := ex.Execute(ctx, plan)
	if err == nil && (preview.Chunks != res.DerivedChunksDeleted || preview.Documents != res.DocumentsErased) {
		d.t.Errorf("the preview says %d documents and %d chunks, the run %d and %d", preview.Documents, preview.Chunks, res.DocumentsErased, res.DerivedChunksDeleted)
	}
	return res, err
}

func (d *docErase) wantGone() {
	d.t.Helper()
	if exists1435(d.folder) {
		d.t.Error("the extracted text is still on the disk")
	}
	for what, q := range map[string]string{
		"document row": `SELECT count(*) FROM extracted_documents WHERE project_id = $1`,
		"memory chunk": `SELECT count(*) FROM project_memory_chunks WHERE project_id = $1`,
		"graph entity": `SELECT count(*) FROM knowledge_entities WHERE project_id = $1`,
		"graph edge":   `SELECT count(*) FROM knowledge_edges WHERE project_id = $1`,
		"quarantine":   `SELECT count(*) FROM project_memory_quarantine WHERE project_id = $1`,
		"link":         `SELECT count(*) FROM data_subject_links WHERE project_id = $1`,
	} {
		if n := d.count(q, d.proj); n != 0 {
			d.t.Errorf("%s: %d left, want 0", what, n)
		}
	}
}

func TestSubjectErase1435_DocumentWithoutItsSourceFile(t *testing.T) {
	d := newDocErase(t)
	other := folderWith(t, filepath.Join(d.root, d.proj, "extracted", "another"))
	d.link(datasubject.TableExtractedDocuments, d.doc)
	res, err := d.run()
	if err != nil || !res.Complete() {
		t.Fatalf("Execute: %+v, %v", res, err)
	}
	d.wantGone()
	if !exists1435(other) {
		t.Error("the folder of another document was removed")
	}
	if res.DocumentsErased != 1 || res.DerivedChunksDeleted != 1 || res.DerivedGraphEntitiesDeleted != 2 || res.DerivedGraphEdgesDeleted != 1 || len(res.SourceFilesKept) != 0 {
		t.Errorf("result: %+v", res)
	}
}

func TestSubjectErase1435_TheSourceFileThatStaysIsReported(t *testing.T) {
	d := newDocErase(t)
	file := d.sourceFile()
	d.exec(`INSERT INTO project_memory_quarantine (id, project_id, source_artifact_id, content, content_hash, failed_gate) VALUES ($1, $2, $3, 'Anna', md5($1), 'g')`,
		d.doc+"-q", d.proj, d.art)
	d.link(datasubject.TableExtractedDocuments, d.doc)
	res, err := d.run()
	if err != nil {
		t.Fatal(err)
	}
	d.wantGone()
	if !exists1435(file) || d.count(`SELECT count(*) FROM artifacts WHERE id = $1`, d.art) != 1 {
		t.Error("the source file is not linked to the person and must stay")
	}
	if len(res.SourceFilesKept) != 1 || res.SourceFilesKept[0].ArtifactID != d.art {
		t.Errorf("SourceFilesKept = %+v, want the source file", res.SourceFilesKept)
	}
	said := false
	for _, e := range res.Narrative(nil).Entries {
		said = said || (e.RowID == d.art && e.Outcome == datasubject.NarrativeSourceFileKept)
	}
	if !said {
		t.Error("the report to the person does not name the file that stays")
	}
}

// Linked to both, in either order: everything goes and nothing is reported as kept.
func TestSubjectErase1435_DocumentAndSourceFile(t *testing.T) {
	d := newDocErase(t)
	file := d.sourceFile()
	d.link(datasubject.TableExtractedDocuments, d.doc)
	d.link(datasubject.TableArtifacts, d.art)
	res, err := d.run()
	if err != nil || !res.Complete() || len(res.SourceFilesKept) != 0 {
		t.Fatalf("Execute: %+v, %v", res, err)
	}
	if exists1435(file) || exists1435(d.folder) || d.count(`SELECT count(*) FROM project_memory_chunks WHERE project_id = $1`, d.proj) != 0 {
		t.Error("something is left")
	}
}

func TestSubjectErase1435_AFailureKeepsTheRowAndASecondRunFinishes(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete in a read-only folder")
	}
	d := newDocErase(t)
	d.link(datasubject.TableExtractedDocuments, d.doc)
	sections := filepath.Join(d.folder, "sections")
	if err := os.Chmod(sections, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sections, 0o700) })
	res, err := d.run()
	if err == nil || len(res.Failed) != 1 || res.RowsDeleted != 0 {
		t.Fatalf("Execute: %+v, %v; want one failure", res, err)
	}
	if d.count(`SELECT count(*) FROM extracted_documents WHERE id = $1`, d.doc) != 1 || d.count(`SELECT count(*) FROM project_memory_chunks WHERE id = $1`, d.chunk) != 1 {
		t.Error("the rows went although the folder is still there")
	}
	if err := os.Chmod(sections, 0o700); err != nil {
		t.Fatal(err)
	}
	if res, err = d.run(); err != nil || !res.Complete() {
		t.Fatalf("second run: %+v, %v", res, err)
	}
	d.wantGone()
}

// The path comes from the database: only <root>/<project>/extracted/<folder> of
// the document's own project, that no other document names, may be removed.
func TestSubjectErase1435_AnotherFolderIsRefused(t *testing.T) {
	for name, path := range map[string]func(d *docErase) string{
		"source file": func(d *docErase) string { return d.sourceFile() },
		"all extracted text of the project": func(d *docErase) string {
			return filepath.Join(d.root, d.proj, "extracted")
		},
		"another project": func(d *docErase) string { return folderWith(d.t, filepath.Join(d.root, "p2", "extracted", "x")) },
		"below a folder":  func(d *docErase) string { return filepath.Join(d.folder, "sections") },
		"a link to another document": func(d *docErase) string {
			other := folderWith(d.t, filepath.Join(d.root, d.proj, "extracted", "other"))
			link := filepath.Join(d.root, d.proj, "extracted", "link")
			if err := os.Symlink(other, link); err != nil {
				d.t.Fatal(err)
			}
			return link
		},
		"a folder that another document names": func(d *docErase) string {
			d.exec(`INSERT INTO extracted_documents (id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, extracted_at)
				VALUES ($1, $2, $1, 'pdf', '1', 'application/pdf', $3, now())`, d.doc+"-2", d.proj, d.folder)
			return d.folder
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			d := newDocErase(t)
			p := path(d)
			d.exec(`UPDATE extracted_documents SET storage_path = $1 WHERE id = $2`, p, d.doc)
			d.link(datasubject.TableExtractedDocuments, d.doc)
			res, err := d.run()
			if err == nil || len(res.Failed) != 1 {
				t.Fatalf("Execute: %+v, %v; want a refusal", res, err)
			}
			if !exists1435(p) || d.count(`SELECT count(*) FROM extracted_documents WHERE id = $1`, d.doc) != 1 || d.count(`SELECT count(*) FROM project_memory_chunks WHERE id = $1`, d.chunk) != 1 {
				t.Error("something was deleted")
			}
		})
	}
}

// A linked memory chunk took its search vector along, but not the graph built
// from it nor its quarantined copy.
func TestSubjectErase1435_AChunkTakesItsGraphAlong(t *testing.T) {
	d := newDocErase(t)
	d.exec(`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate, released_chunk_id) VALUES ($1, $2, 'Anna', md5($1), 'g', $3)`,
		d.chunk+"-q", d.proj, d.chunk)
	d.link(datasubject.TableProjectMemoryChunks, d.chunk)
	res, err := d.run()
	if err != nil || res.RowsDeleted != 1 || res.DerivedGraphEntitiesDeleted != 2 || res.DerivedGraphEdgesDeleted != 1 || res.QuarantinedCopiesDeleted != 1 {
		t.Fatalf("Execute: %+v, %v; want 1 row, 2 entities, 1 edge, 1 copy", res, err)
	}
	for _, table := range []string{"project_memory_chunks", "knowledge_entities", "knowledge_edges", "project_memory_quarantine"} {
		if n := d.count(`SELECT count(*) FROM `+table+` WHERE project_id = $1`, d.proj); n != 0 {
			t.Errorf("%s: %d left", table, n)
		}
	}
	if !exists1435(d.folder) {
		t.Error("the document is not linked and must stay")
	}
}
