package ui

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/onboarding"
)

// GitHub #1191: the owner's page accepts a wide model that shortens, saves
// the setting both ways, and names the projects a new model leaves behind.
func TestModelProvider1191_SavesShorteningAndNamesProjects(t *testing.T) {
	for _, shortened := range []bool{true, false} {
		typed := "1024"
		if shortened {
			typed = "2560" // what an older install saved (review 2026-12-24 B1)
		}
		r, mp := rig807(t, onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 1024, Shortened: shortened})
		WithOwnerEmbeddedProjects(func(context.Context) ([]string, error) { return []string{"assistant"}, nil })(r.srv)
		r.srv.onboardingDetector.Config.Memory.EmbeddingModel = "bge-m3"
		rec := r.do(t, http.MethodPost, owner754, memForm807(map[string]string{"embedding_dimension": typed}))
		if rec.Code != http.StatusOK || len(mp.calls) != 1 || !mp.calls[0].MayShorten {
			t.Fatalf("status %d, probes %+v; want one that may shorten", rec.Code, mp.calls)
		}
		want := "embedding_dimension: 1024\n  embedding_shorten: false"
		if shortened {
			want = "embedding_dimension: 1024\n  embedding_shorten: true"
		}
		if !strings.Contains(r.file(t), want) {
			t.Errorf("config lacks %q:\n%s", want, r.file(t))
		}
		if page := rec.Body.String(); !strings.Contains(page, "in these projects: assistant") || !strings.Contains(page, "ask your operator to run") || !strings.Contains(page, "vornikctl memory reembed --project") {
			t.Error("the page does not name the project and the command")
		}
		if got := strings.Contains(rec.Body.String(), "less exact"); got != shortened {
			t.Errorf("the page says search is less exact: %v, want %v", got, shortened)
		}
	}
}

// The database did not say how wide the column is, so nothing was learned
// about shortening: the saved model keeps its setting.
func TestModelProvider1191_AnUndecidedSaveKeepsShortening(t *testing.T) {
	r, _ := rig807(t, onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 1024, Shortened: true})
	if rec := r.do(t, http.MethodPost, owner754, memForm807(nil)); rec.Code != http.StatusOK {
		t.Fatalf("first save = %d", rec.Code)
	}
	WithOwnerMemoryProbe(&memProbe807{res: onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 2560,
		Failures: []onboarding.CheckFailure{{Name: onboarding.FailureEmbeddingWidthUnchecked, Severity: "advisory"}}}})(r.srv)
	if rec := r.do(t, http.MethodPost, owner754, memForm807(nil)); rec.Code != http.StatusOK {
		t.Fatalf("second save = %d", rec.Code)
	}
	if got := r.file(t); !strings.Contains(got, "embedding_dimension: 1024\n  embedding_shorten: true") {
		t.Errorf("the setting was lost:\n%s", got)
	}
}
