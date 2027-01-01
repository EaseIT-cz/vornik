package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1191 (production, 2026-12-20): the memory step saved a model whose
// 4096-dimension vectors the 1024 column refuses. The commit now answers 400
// and writes nothing, under force too: force is for a provider that is down,
// and no retry makes this model fit.
func TestSetupMemoryCommit1191_RefusesAWidthTheColumnCannotStore(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%v", force), func(t *testing.T) {
			v := onboarding.NewMemoryValidatorWithProbe(func(context.Context, memory.Config) ([]float32, error) {
				return make([]float32, 4096), nil
			}, time.Second).WithColumnWidth(func(context.Context) (int, error) { return 1024, nil })
			srv, configPath, secretsDir := newMemoryCommitServer(t, v)
			before, _ := os.ReadFile(configPath)
			rec := httptest.NewRecorder()
			NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/memory/commit",
				fmt.Sprintf(`{"enabled":true,"embedding_endpoint":"http://e/v1","embedding_api_key":"k","embedding_model":"wide-model","force":%v}`, force)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body)
			}
			for _, want := range []string{"wide-model", "4096", "1024"} {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("the answer does not name %s: %s", want, rec.Body)
				}
			}
			if after, _ := os.ReadFile(configPath); string(after) != string(before) {
				t.Errorf("config was written:\n%s", after)
			}
			if _, err := os.Stat(secretsDir); !os.IsNotExist(err) {
				t.Error("the key was written")
			}
		})
	}
}

// The health check named the wrong cause: a model that answers with vectors
// that do not fit read as "The embedding service did not answer".
func TestSetupHealth1191_NamesAWidthThatDoesNotFit(t *testing.T) {
	width := onboarding.MemoryValidationResult{Failures: []onboarding.CheckFailure{{Name: onboarding.FailureEmbeddingWidth, Message: "the 4096-dimension vectors do not fit", Remediation: "Use a model that returns 1024 dimensions."}}}
	for _, c := range []struct {
		res  onboarding.MemoryValidationResult
		want string
	}{
		{width, "the 4096-dimension vectors do not fit. Use a model that returns 1024 dimensions."},
		{onboarding.MemoryValidationResult{}, "The embedding service did not answer. Check it in Long-term memory with Test embedding."},
		{onboarding.MemoryValidationResult{EmbeddingOK: true}, ""},
	} {
		if got := setupMemoryProblem(c.res); got != c.want {
			t.Errorf("problem = %q, want %q", got, c.want)
		}
	}
}
