package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/onboarding"
)

// wideModel1191 is the real validator over a model with 2560-number vectors
// that returns 1024 when asked for them.
func wideModel1191() onboarding.MemoryValidator {
	return onboarding.NewMemoryValidatorWithProbe(func(_ context.Context, c memory.Config) ([]float32, error) {
		if c.EmbeddingShorten {
			return make([]float32, c.EmbeddingDimension), nil
		}
		return make([]float32, 2560), nil
	}, time.Second).WithColumnWidth(func(context.Context) (int, error) { return 1024, nil })
}

func commit1191(t *testing.T, srv *Server, path, model, extra string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/memory/"+path,
		`{"enabled":true,"embedding_endpoint":"http://e/v1","embedding_model":"`+model+`"`+extra+`}`))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

// GitHub #1191: a wide model that shortens is saved with the setting the
// running memory needs, and the next model's save clears it.
func TestSetupMemory1191_SavesAndClearsShortening(t *testing.T) {
	srv, configPath, _ := newMemoryCommitServer(t, wideModel1191())
	saved := func() *config.Config {
		cfg, err := config.LoadFromPath(configPath)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if code, body := commit1191(t, srv, "validate", "qwen3-embedding:4b", ""); code != http.StatusOK || body["embedding_ok"] != true || body["shortened"] != true {
		t.Fatalf("validate = %d %v, want a shortened model that passes", code, body)
	}
	if code, body := commit1191(t, srv, "commit", "qwen3-embedding:4b", ""); code != http.StatusOK {
		t.Fatalf("commit = %d %v", code, body)
	}
	if m := saved().Memory; !m.EmbeddingShorten || m.EmbeddingDimension != 1024 {
		t.Fatalf("saved shorten=%v dimension=%d, want true and 1024", m.EmbeddingShorten, m.EmbeddingDimension)
	}
	// An older install saved 2560, and setup fills it in (review 2026-12-24 B1).
	if code, body := commit1191(t, srv, "commit", "qwen3-embedding:4b", `,"embedding_dimension":2560`); code != http.StatusOK {
		t.Fatalf("commit with 2560 = %d %v", code, body)
	}
	if m := saved().Memory; !m.EmbeddingShorten || m.EmbeddingDimension != 1024 {
		t.Fatalf("2560 declared: saved shorten=%v dimension=%d, want true and 1024", m.EmbeddingShorten, m.EmbeddingDimension)
	}
	srv.setupMemoryValidator = stubMemoryValidator{result: onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 1024}}
	if code, body := commit1191(t, srv, "commit", "bge-m3", ""); code != http.StatusOK {
		t.Fatalf("commit = %d %v", code, body)
	}
	raw, _ := os.ReadFile(configPath)
	if saved().Memory.EmbeddingShorten || !strings.Contains(string(raw), "embedding_shorten: false") {
		t.Fatalf("a model that fits kept the setting:\n%s", raw)
	}
}

// A save that learned nothing about shortening (the provider was down and the
// save forced, or the database did not say how wide the column is) keeps what
// the config file says for that model; another model gets none. The running
// config is no guide: the file may have been saved since the start.
func TestSetupMemory1191_AnUndecidedSaveKeepsTheSavedShortening(t *testing.T) {
	unread := onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 2560,
		Failures: []onboarding.CheckFailure{{Name: onboarding.FailureEmbeddingWidthUnchecked, Severity: "advisory"}}}
	for name, res := range map[string]onboarding.MemoryValidationResult{"down": {}, "column not read": unread} {
		for model, want := range map[string]bool{"qwen3-embedding:4b": true, "bge-m3": false} {
			srv, configPath, _ := newMemoryCommitServer(t, stubMemoryValidator{result: res})
			srv.config = &config.Config{} // runs another model
			srv.config.Memory.EmbeddingModel = "bge-m3"
			if err := os.WriteFile(configPath, []byte("memory:\n  enabled: true\n  embedding_model: qwen3-embedding:4b\n  embedding_dimension: 1024\n  embedding_shorten: true\napi:\n  auth_enabled: false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, body := commit1191(t, srv, "commit", model, `,"force":true`); code != http.StatusOK {
				t.Fatalf("%s, %s: commit = %d %v", name, model, code, body)
			}
			cfg, err := config.LoadFromPath(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Memory.EmbeddingShorten != want || (want && cfg.Memory.EmbeddingDimension != 1024) {
				t.Errorf("%s, %s: shorten = %v at %d, want %v", name, model, cfg.Memory.EmbeddingShorten, cfg.Memory.EmbeddingDimension, want)
			}
		}
	}
}

// Review of 7993ce55c: the real check over a shortened install. A column with no
// width of its own, or one that was not read, decides nothing, so the saved
// width stays, also when setup or the owner typed the model's full width. A
// typed width that a known column takes is saved, also during an outage.
func TestSetupMemory1191_AnUnknownColumnWidthKeepsTheSavedWidth(t *testing.T) {
	for name, c := range map[string]struct {
		column    int
		columnErr error
		down      bool
		extra     string
		unset     bool
		want      int
	}{
		// Unset means the column's width at start, so it stays unset.
		"no width, 2560 typed over an unset one": {extra: `,"embedding_dimension":2560`, unset: true},
		"no width, blank":                        {extra: ``, want: 1024},
		"no width, 2560 typed":                   {extra: `,"embedding_dimension":2560`, want: 1024},
		"not read, blank":                        {columnErr: errors.New("down"), want: 1024},
		"not read, 2560 typed":                   {columnErr: errors.New("down"), extra: `,"embedding_dimension":2560`, want: 1024},
		"outage, the new column":                 {column: 2000, down: true, extra: `,"embedding_dimension":2000,"force":true`, want: 2000},
		"outage, blank dimension":                {column: 1024, down: true, extra: `,"force":true`, want: 1024},
	} {
		v := onboarding.NewMemoryValidatorWithProbe(func(context.Context, memory.Config) ([]float32, error) {
			if c.down {
				return nil, errors.New("connection refused")
			}
			return make([]float32, 2560), nil
		}, time.Second).WithColumnWidth(func(context.Context) (int, error) { return c.column, c.columnErr })
		srv, configPath, _ := newMemoryCommitServer(t, v)
		dimension := "  embedding_dimension: 1024\n"
		if c.unset {
			dimension = ""
		}
		if err := os.WriteFile(configPath, []byte("memory:\n  enabled: true\n  embedding_model: qwen3-embedding:4b\n"+dimension+"  embedding_shorten: true\napi:\n  auth_enabled: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, body := commit1191(t, srv, "commit", "qwen3-embedding:4b", c.extra); code != http.StatusOK {
			t.Errorf("%s: commit = %d %v", name, code, body)
			continue
		}
		cfg, err := config.LoadFromPath(configPath)
		if err != nil {
			t.Fatal(err)
		}
		if m := cfg.Memory; !m.EmbeddingShorten || m.EmbeddingDimension != c.want {
			t.Errorf("%s: saved shorten=%v dimension=%d, want true and %d", name, m.EmbeddingShorten, m.EmbeddingDimension, c.want)
		}
	}
}

// The health check judges what runs: a wide model works only when the running
// daemon asks for short vectors.
func TestSetupHealth1191_FollowsTheRunningSetting(t *testing.T) {
	for _, on := range []bool{true, false} {
		probes := 0
		srv := NewServer(WithSetupMemoryValidator(onboarding.NewMemoryValidatorWithProbe(func(_ context.Context, c memory.Config) ([]float32, error) {
			probes++
			if c.EmbeddingShorten {
				return make([]float32, c.EmbeddingDimension), nil
			}
			return make([]float32, 2560), nil
		}, time.Second).WithColumnWidth(func(context.Context) (int, error) { return 1024, nil })))
		srv.config = &config.Config{}
		m := &srv.config.Memory
		m.Enabled, m.EmbeddingEndpoint, m.EmbeddingModel, m.EmbeddingDimension, m.EmbeddingShorten = true, "http://e/v1", "qwen3-embedding:4b", 1024, on
		if got := srv.setupMemoryHealth(context.Background()); got.OK != on || (!on && !strings.Contains(got.Detail, "2560")) {
			t.Errorf("setting %v: %+v", on, got)
		}
		if probes != 1 {
			t.Errorf("setting %v: %d requests, want the one the daemon sends", on, probes)
		}
	}
}

// A new model does not re-embed what is stored: the save names the projects
// and the command, and starts nothing.
func TestSetupMemoryCommit1191_NamesProjectsToReembed(t *testing.T) {
	two := func(context.Context) ([]string, error) { return []string{"assistant", "research"}, nil }
	none := func(context.Context) ([]string, error) { return nil, nil }
	down := func(context.Context) ([]string, error) { return nil, errors.New("db.internal refused") }
	for name, c := range map[string]struct {
		running string
		list    EmbeddedProjects
		want    []string
	}{
		"another model":       {"bge-m3", two, []string{"assistant, research", "vornikctl memory reembed --project <id>", "After Vornik restarts"}},
		"the same model":      {"new-model", two, nil},
		"nothing stored":      {"bge-m3", none, nil},
		"could not be listed": {"bge-m3", down, []string{"could not be checked", "vornikctl memory reembed --project <id>"}},
		"not wired":           {"bge-m3", nil, nil},
	} {
		srv, _, _ := newMemoryCommitServer(t, stubMemoryValidator{result: onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 1024}})
		WithSetupEmbeddedProjects(c.list)(srv)
		srv.config = &config.Config{}
		srv.config.Memory.EmbeddingModel = c.running
		code, body := commit1191(t, srv, "commit", "new-model", "")
		got, _ := body["reembed_notice"].(string)
		if code != http.StatusOK || (len(c.want) == 0) != (got == "") || strings.Contains(got, "db.internal") ||
			slices.ContainsFunc(c.want, func(w string) bool { return !strings.Contains(got, w) }) {
			t.Errorf("%s: %d, notice %q, want %q", name, code, got, c.want)
		}
	}
}
