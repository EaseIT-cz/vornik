package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// The validator the daemon wires reads this database's column (GitHub #1191):
// the check in internal/onboarding does nothing without it.
func TestSetupMemoryValidator1191_ReadsTheColumn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": make([]float32, 4096)}}})
	}))
	defer srv.Close()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectQuery("SELECT atttypmod FROM pg_attribute").WillReturnRows(sqlmock.NewRows([]string{"atttypmod"}).AddRow(1024))

	c := &Container{DB: db, Config: &config.Config{}}
	res := c.withColumnWidth(onboarding.NewMemoryValidator()).Validate(context.Background(),
		onboarding.MemoryConfigProposal{Enabled: true, EmbeddingEndpoint: srv.URL + "/v1", EmbeddingModel: "wide"})
	if res.EmbeddingOK || len(res.Failures) != 1 || !strings.Contains(res.Failures[0].Message, "4096") {
		t.Fatalf("a 4096-dimension model was not refused: %+v", res)
	}
}

// The setup page's list of projects to re-embed reads this database, and asks
// SQLite, which stores no vectors, nothing.
func TestProjectsWithVectors1191(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	c := &Container{DB: db, Config: &config.Config{}}
	c.Config.Database.Driver = "sqlite"
	if got, err := c.projectsWithVectors(context.Background()); err != nil || got != nil {
		t.Fatalf("sqlite: %v %v", got, err)
	}
	mock.ExpectQuery("SELECT DISTINCT project_id FROM project_memory_chunks WHERE embedding IS NOT NULL").
		WillReturnRows(sqlmock.NewRows([]string{"project_id"}).AddRow("assistant"))
	c.Config.Database.Driver = "postgres"
	if got, err := c.projectsWithVectors(context.Background()); err != nil || len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("postgres: %v %v", got, err)
	}
}

// The saved setting reaches the embedder: without it a wide model setup
// accepted would be asked for full vectors, and every note refused.
func TestMemoryConfig1191_CarriesShortening(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := &config.Config{}
		cfg.Memory.EmbeddingDimension, cfg.Memory.EmbeddingShorten = 1024, on
		if got := memoryConfig(cfg); got.EmbeddingShorten != on || got.EmbeddingDimension != 1024 {
			t.Errorf("setting %v: shorten=%v dimension=%d", on, got.EmbeddingShorten, got.EmbeddingDimension)
		}
	}
}

// GitHub #1318: the setting must reach the search, or a limit of 50 still
// returns 40.
func TestMemoryConfig1318_CarriesCandidatesPerArm(t *testing.T) {
	cfg := &config.Config{}
	cfg.Memory.SearchCandidatesPerArm = 50
	if got := memoryConfig(cfg).SearchCandidatesPerArm; got != 50 {
		t.Errorf("SearchCandidatesPerArm = %d, want 50", got)
	}
}
