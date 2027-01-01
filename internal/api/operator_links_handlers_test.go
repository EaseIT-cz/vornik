package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// fakeOperatorIdentityLinkRepo is an in-memory link store for handler tests.
type fakeOperatorIdentityLinkRepo struct {
	rows map[string]*persistence.OperatorIdentityLink
}

func (f *fakeOperatorIdentityLinkRepo) Get(_ context.Context, id string) (*persistence.OperatorIdentityLink, error) {
	row, ok := f.rows[id]
	if !ok {
		return nil, persistence.ErrNotFound
	}
	cp := *row
	return &cp, nil
}
func (f *fakeOperatorIdentityLinkRepo) ListForOperator(_ context.Context, operatorID string) ([]*persistence.OperatorIdentityLink, error) {
	var out []*persistence.OperatorIdentityLink
	for _, r := range f.rows {
		if r.OperatorID == operatorID {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeOperatorIdentityLinkRepo) Upsert(_ context.Context, l *persistence.OperatorIdentityLink) error {
	cp := *l
	f.rows[l.ChannelSpeakerID] = &cp
	return nil
}
func (f *fakeOperatorIdentityLinkRepo) Delete(_ context.Context, id string) error {
	delete(f.rows, id)
	return nil
}
func (f *fakeOperatorIdentityLinkRepo) DeleteAllForOperator(_ context.Context, operatorID string) error {
	for id, r := range f.rows {
		if r.OperatorID == operatorID {
			delete(f.rows, id)
		}
	}
	return nil
}

func TestFakeOperatorIdentityLinkRepo_MissContract(t *testing.T) {
	repotest.AssertMiss(t, "OperatorIdentityLinkRepository.Get", func() (*persistence.OperatorIdentityLink, error) {
		return (&fakeOperatorIdentityLinkRepo{}).Get(context.Background(), "tg:none")
	})
}

// GitHub #1654: DeleteOperatorLink must honour the operator in the path.
func TestDeleteOperatorLink_WrongOperatorIs404AndKeepsRow(t *testing.T) {
	repo := &fakeOperatorIdentityLinkRepo{rows: map[string]*persistence.OperatorIdentityLink{
		"tg:111": {ChannelSpeakerID: "tg:111", OperatorID: "op-b"},
	}}
	s := newOperatorAPIServer(newStubOperatorProfileRepo())
	s.operatorIdentityLinkRepo = repo
	rec := httptest.NewRecorder()
	s.DeleteOperatorLink(rec, withAdminKey(httptest.NewRequest(http.MethodDelete, "/api/v1/operators/op-a/links/tg:111", nil)), "op-a", "tg:111")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status: %d, want 404", rec.Code)
	}
	if _, err := repo.Get(context.Background(), "tg:111"); err != nil {
		t.Fatalf("row must still exist: %v", err)
	}
	// Correct operator deletes.
	rec = httptest.NewRecorder()
	s.DeleteOperatorLink(rec, withAdminKey(httptest.NewRequest(http.MethodDelete, "/api/v1/operators/op-b/links/tg:111", nil)), "op-b", "tg:111")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status: %d, want 204", rec.Code)
	}
	if _, err := repo.Get(context.Background(), "tg:111"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("row must be gone: %v", err)
	}
	// `vornikctl operator unlink` names no operator: "_" stands for it.
	if err := repo.Upsert(context.Background(), &persistence.OperatorIdentityLink{ChannelSpeakerID: "tg:222", OperatorID: "op-b"}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.DeleteOperatorLink(rec, withAdminKey(httptest.NewRequest(http.MethodDelete, "/api/v1/operators/_/links/tg:222", nil)), "_", "tg:222")
	if rec.Code != http.StatusNoContent || len(repo.rows) != 0 {
		t.Fatalf("unlink from the command line: status %d, %d rows left", rec.Code, len(repo.rows))
	}
	// Missing link also 404.
	rec = httptest.NewRecorder()
	s.DeleteOperatorLink(rec, withAdminKey(httptest.NewRequest(http.MethodDelete, "/api/v1/operators/op-b/links/tg:111", nil)), "op-b", "tg:111")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing status: %d, want 404", rec.Code)
	}
}
