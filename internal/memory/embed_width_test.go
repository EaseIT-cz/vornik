package memory

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestWidthRefusal1191(t *testing.T) {
	for _, tc := range []struct{ width, column int }{{1024, 1024}, {0, 1024}, {4096, 0}} {
		if msg := WidthRefusal("m", tc.width, tc.column); msg != "" {
			t.Errorf("WidthRefusal(%d, %d) = %q, want none", tc.width, tc.column, msg)
		}
	}
	for _, width := range []int{768, 1536, 4096} {
		if msg := WidthRefusal("m", width, 1024); !strings.Contains(msg, `"m"`) || !strings.Contains(msg, "1024") {
			t.Errorf("WidthRefusal(%d, 1024) = %q", width, msg)
		}
	}
}

func TestEmbeddingColumnWidth1191(t *testing.T) {
	for name, tc := range map[string]struct {
		rows    *sqlmock.Rows
		err     error
		want    int
		wantErr bool
	}{
		"vector(1024)":       {rows: sqlmock.NewRows([]string{"atttypmod"}).AddRow(1024), want: 1024},
		"vector, no width":   {rows: sqlmock.NewRows([]string{"atttypmod"}).AddRow(-1), want: 0},
		"no pgvector column": {rows: sqlmock.NewRows([]string{"atttypmod"}), want: 0},
		"not read":           {err: errors.New("no such table: pg_attribute"), wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			q := mock.ExpectQuery("SELECT atttypmod FROM pg_attribute")
			if tc.err != nil {
				q.WillReturnError(tc.err)
			} else {
				q.WillReturnRows(tc.rows)
			}
			got, err := EmbeddingColumnWidth(context.Background(), db)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("got %d, %v; want %d, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	if w, err := EmbeddingColumnWidth(context.Background(), nil); w != 0 || err != nil {
		t.Fatalf("nil db: %d, %v", w, err)
	}
}

// A refused embedder answers every caller with the reason, never a vector,
// and memory reads as keyword search only (GitHub #1191).
func TestNew1191_RefusedEmbedderSaysWhy(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectQuery("SELECT atttypmod FROM pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"atttypmod"}).AddRow(1024))
	m, err := New(Config{EmbeddingEndpoint: "http://embedder.invalid/v1", EmbeddingModel: "wide", EmbeddingDimension: 4096}, db, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Embedder.Embed(context.Background(), EmbedScope{ProjectID: "p", CallSite: EmbedCallSiteIngest}, []string{"x"})
	var ee *EmbedError
	if !errors.As(err, &ee) || ee.Reason != EmbedReasonDimensionMismatch || ee.Got != 4096 || ee.Want != 1024 || !strings.Contains(err.Error(), `"wide"`) {
		t.Fatalf("err = %v, want a dimension_mismatch naming the model and both widths", err)
	}
	if _, err := m.Embedder.EmbedQuery(context.Background(), EmbedScope{ProjectID: "p", CallSite: EmbedCallSiteSearchQuery}, "x"); !errors.As(err, &ee) {
		t.Fatalf("EmbedQuery err = %v", err)
	}
	if !m.Searcher.queryEmbeddingUnavailable() {
		t.Fatal("recall must run on keywords while the embedder is refused")
	}
}
