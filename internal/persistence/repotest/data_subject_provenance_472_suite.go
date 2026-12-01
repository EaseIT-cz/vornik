package repotest

// GitHub #472 (GDPR data-subject rights design §4.23): the reads behind
// per-item origins and vornikctl subject provenance, on both drivers. The
// origin builders' wording is pinned by subjectstore's unit tests; this
// pins what only a real database shows: the link's created_at, the origin
// built from real columns (and without ids on a shared row), and the
// artifact chain.

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// ProvenanceStore is the surface the provenance suite drives.
type ProvenanceStore interface {
	DataSubjectStore
	Provenance(ctx context.Context, subjectID string) ([]datasubject.Item, error)
	SubjectsForArtifact(ctx context.Context, artifactID string) ([]subjectstore.ArtifactSubject, error)
}

// Exec runs one seeding statement ($N placeholders, the same on both drivers).
type Exec func(ctx context.Context, query string, args ...any) error

// RunDataSubjectProvenanceSuite seeds an artifact, its extracted document, a
// memory chunk from each, and one unrelated chunk, links three people to
// them, and checks origins, linked-on dates and the artifact chain.
func RunDataSubjectProvenanceSuite(t *testing.T, s ProvenanceStore, exec Exec) {
	t.Helper()
	ctx := context.Background()
	proj := uniqueID("proj")
	art, doc := uniqueID("art"), uniqueID("doc")
	chunkFromArt, chunkFromDoc, chunkElsewhere := uniqueID("chunk"), uniqueID("chunk"), uniqueID("chunk")
	when := "2026-11-20 09:30:00+00"
	seed := func(q string, args ...any) {
		t.Helper()
		if err := exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seed(`INSERT INTO artifacts (id, project_id, name, artifact_class, storage_path, created_at, origin)
		VALUES ($1, $2, 'cv-of-jane-smith.pdf', 'INPUT', '/x', $3, 'upload')`, art, proj, when)
	seed(`INSERT INTO extracted_documents (id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, extracted_at)
		VALUES ($1, $2, $3, 'pdf', '1', 'application/pdf', '/y', $4)`, doc, proj, art, when)
	for _, c := range []struct{ id, artifact, derived string }{{chunkFromArt, art, ""}, {chunkFromDoc, "", doc}, {chunkElsewhere, "", ""}} {
		seed(`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash, created_at, artifact_id, derived_from_extracted_document_id)
			VALUES ($1, $2, 'notes-about-jane-smith', 'text', $1, $3, NULLIF($4, ''), NULLIF($5, ''))`,
			c.id, proj, when, c.artifact, c.derived)
	}
	jane, john, other := mustSubject(ctx, t, s, "jane"), mustSubject(ctx, t, s, "john"), mustSubject(ctx, t, s, "unrelated")
	link := func(subj string, table datasubject.LinkableTable, row string) {
		t.Helper()
		if err := s.AddLink(ctx, subj, datasubject.Link{Table: table, RowID: row, ProjectID: proj,
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.UnknownExclusivity}); err != nil {
			t.Fatalf("link %s: %v", table, err)
		}
	}
	link(jane, datasubject.TableArtifacts, art)
	link(jane, datasubject.TableProjectMemoryChunks, chunkFromDoc)
	link(john, datasubject.TableExtractedDocuments, doc)
	link(john, datasubject.TableArtifacts, art) // the artifact row is shared by jane and john
	link(other, datasubject.TableProjectMemoryChunks, chunkElsewhere)

	provenanceLinkedOnAndOrigins(ctx, t, s, jane)
	provenanceArtifactChain(ctx, t, s, art, jane, john, other)
}

func provenanceLinkedOnAndOrigins(ctx context.Context, t *testing.T, s ProvenanceStore, jane string) {
	t.Helper()
	links, err := s.ListLinks(ctx, jane)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if l.CreatedAt.IsZero() || time.Since(l.CreatedAt) > time.Hour {
			t.Errorf("link %s/%s: CreatedAt %v, want the time it was made", l.Table, l.RowID, l.CreatedAt)
		}
	}
	items, err := s.CollectItems(ctx, jane, links)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if strings.Contains(it.Origin, "jane") || it.LinkedOn.IsZero() {
			t.Errorf("%s: origin %q (no names allowed), linked on %v", it.Table, it.Origin, it.LinkedOn)
		}
		switch it.Table {
		case datasubject.TableArtifacts: // shared: no ids in the subject's export
			if it.Origin != "a file in this deployment (upload) on 2026-11-20" {
				t.Errorf("shared artifact origin %q", it.Origin)
			}
		case datasubject.TableProjectMemoryChunks:
			if !strings.HasPrefix(it.Origin, "long-term memory recorded on 2026-11-20") {
				t.Errorf("chunk origin %q", it.Origin)
			}
		}
	}
	prov, err := s.Provenance(ctx, jane)
	if err != nil {
		t.Fatal(err)
	}
	if len(prov) != len(links) {
		t.Fatalf("provenance %d items, want %d", len(prov), len(links))
	}
}

func provenanceArtifactChain(ctx context.Context, t *testing.T, s ProvenanceStore, art, jane, john, other string) {
	t.Helper()
	got, err := s.SubjectsForArtifact(ctx, art)
	if err != nil {
		t.Fatal(err)
	}
	via := map[string][]string{}
	for _, a := range got {
		via[a.SubjectID] = append(via[a.SubjectID], string(a.Table))
		if a.LinkedOn.IsZero() || a.DisplayName == "" {
			t.Errorf("%+v: want a display name and a linked-on date", a)
		}
	}
	if len(via[jane]) != 2 || len(via[john]) != 2 {
		t.Errorf("via %v: jane through the artifact and a chunk derived from its document, john through the artifact and its document", via)
	}
	if _, ok := via[other]; ok {
		t.Errorf("a subject linked only to an unrelated chunk was found: %v", via)
	}
}
