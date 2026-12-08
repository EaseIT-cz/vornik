package memory

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// Author attribution (migration 271): the author comes from the
// authenticated key id (or the task creator), read from api_keys inside the
// UPDATE, so no caller-supplied text can set it.

func TestPatchAuthorByArtifact_StampsKeyAndLooksUpLabel(t *testing.T) {
	idx, mock, cleanup := newTestIndexer(t)
	defer cleanup()
	mock.ExpectExec(`UPDATE project_memory_chunks\s+SET author_key_id = \$3,\s+author_label\s+= \(SELECT name FROM api_keys WHERE id = \$3\)`).
		WithArgs("p", "a", "akey_1").
		WillReturnResult(sqlmock.NewResult(0, 2))
	if err := idx.PatchAuthorByArtifact(context.Background(), "p", "a", "akey_1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPatchAuthorFromTaskByArtifact_UsesTaskCreatorKey(t *testing.T) {
	idx, mock, cleanup := newTestIndexer(t)
	defer cleanup()
	mock.ExpectExec(`FROM tasks t\s+WHERE t.id = \$3 AND t.created_by_api_key_id IS NOT NULL`).
		WithArgs("p", "a", "task_1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := idx.PatchAuthorFromTaskByArtifact(context.Background(), "p", "a", "task_1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPatchAuthor_NoOpOnEmptyInputsAndNilReceivers(t *testing.T) {
	idx, mock, cleanup := newTestIndexer(t)
	defer cleanup()
	ctx := context.Background()
	if err := idx.PatchAuthorByArtifact(ctx, "p", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := idx.PatchAuthorFromTaskByArtifact(ctx, "p", "a", ""); err != nil {
		t.Fatal(err)
	}
	var nilIdx *Indexer
	if err := nilIdx.PatchAuthorByArtifact(ctx, "p", "a", "k"); err != nil {
		t.Fatal(err)
	}
	if err := (&Indexer{}).PatchAuthorFromTaskByArtifact(ctx, "p", "a", "t"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil { // nothing was issued
		t.Fatal(err)
	}
}

func TestStampAuthor_KeyBeatsTaskAndNeitherIsNoop(t *testing.T) {
	p, _, _, mock, cleanup := newPipelineTestRig(t)
	defer cleanup()
	ctx := context.Background()

	mock.ExpectExec("UPDATE project_memory_chunks").WithArgs("p", "a", "akey_1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := p.stampAuthor(ctx, "p", "t", "a", "akey_1"); err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec("UPDATE project_memory_chunks c").WithArgs("p", "a", "t").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := p.stampAuthor(ctx, "p", "t", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := p.stampAuthor(ctx, "p", "", "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// ---- read side ----

func newAuthorRepoMock(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepository(db), mock
}

var authorListCols = []string{"id", "task_id", "source_name", "content_class", "content", "created_at", "repo_scope", "author_label", "has_embedding"}

func TestListRecentChunks_AuthorFilterBindsAfterScopeArgs(t *testing.T) {
	repo, mock := newAuthorRepoMock(t)
	mock.ExpectQuery(`AND author_label = \$4`).
		WithArgs("proj", 5, nil, "bob").
		WillReturnRows(sqlmock.NewRows(authorListCols).
			AddRow("c1", "", "companion:codex:note", "decision", "x", time.Now(), "*", "bob", true))
	rows, err := repo.ListRecentChunksWithOptions(context.Background(), "proj", 5, "", false, false, "bob")
	if err != nil || len(rows) != 1 || rows[0].AuthorLabel != "bob" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// only_untagged binds no $3, so the author placeholder moves to $3: an
// unreferenced bound parameter is a Postgres error.
func TestListRecentChunks_AuthorPlaceholderFollowsOnlyUntagged(t *testing.T) {
	repo, mock := newAuthorRepoMock(t)
	mock.ExpectQuery(`AND author_label = \$3`).
		WithArgs("proj", 5, "bob").
		WillReturnRows(sqlmock.NewRows(authorListCols))
	if _, err := repo.ListRecentChunksWithOptions(context.Background(), "proj", 5, "", false, true, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListRecentChunks_NoAuthorAddsNoClause(t *testing.T) {
	repo, mock := newAuthorRepoMock(t)
	mock.ExpectQuery(`FROM project_memory_chunks`).WithArgs("proj", 5, nil).
		WillReturnRows(sqlmock.NewRows(authorListCols))
	if _, err := repo.ListRecentChunksWithOptions(context.Background(), "proj", 5, "", false, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestChunkAuthorLabels_ReturnsOnlyAttributedChunks(t *testing.T) {
	repo, mock := newAuthorRepoMock(t)
	mock.ExpectQuery(`SELECT id, author_label\s+FROM project_memory_chunks`).
		WithArgs("proj", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "author_label"}).AddRow("c1", "alice"))
	got, err := repo.ChunkAuthorLabels(context.Background(), "proj", []string{"c1", "c2"})
	if err != nil || len(got) != 1 || got["c1"] != "alice" {
		t.Fatalf("got=%v err=%v", got, err)
	}
	if empty, err := repo.ChunkAuthorLabels(context.Background(), "proj", nil); err != nil || len(empty) != 0 {
		t.Fatalf("no ids must not query: %v %v", empty, err)
	}
}

func TestListAuthors_CountsLiveChunksPerAuthorWithUnknownBucket(t *testing.T) {
	repo, mock := newAuthorRepoMock(t)
	mock.ExpectQuery(`COALESCE\(author_label, ''\)`).WithArgs("proj").
		WillReturnRows(sqlmock.NewRows([]string{"author", "n"}).AddRow("bob", 40).AddRow("", 7))
	got, err := repo.ListAuthors(context.Background(), "proj")
	if err != nil || len(got) != 2 || got[0] != (AuthorCount{"bob", 40}) || got[1] != (AuthorCount{"", 7}) {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestStampAuthor_SwitchedOffIssuesNothing(t *testing.T) {
	p, _, _, mock, cleanup := newPipelineTestRig(t)
	defer cleanup()
	p.cfg.AuthorAttribution = func() bool { return false }
	if err := p.stampAuthor(context.Background(), "p", "t", "a", "akey_1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil { // no UPDATE expected, none issued
		t.Fatal(err)
	}
}

func TestStampAuthor_SwitchedOnStamps(t *testing.T) {
	p, _, _, mock, cleanup := newPipelineTestRig(t)
	defer cleanup()
	p.cfg.AuthorAttribution = func() bool { return true }
	mock.ExpectExec("UPDATE project_memory_chunks").WithArgs("p", "a", "akey_1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := p.stampAuthor(context.Background(), "p", "t", "a", "akey_1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
