package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type failingMap struct{}

func (failingMap) SampleProjection(interface{ Done() <-chan struct{} }, string, []string, int) ([]VizPoint, error) {
	return nil, context.DeadlineExceeded
}

// GitHub #1580: the map of a large project ran out of time, and the page said
// that the project had nothing to show.
func TestMemoryMapThatFailedSaysSo(t *testing.T) {
	srv := NewServer(WithCorpusEpochRepository(&uiStubEpochRepo{}), WithMemoryQuarantineRepository(&uiStubQuarantineRepo{}), WithVectorVizSource(failingMap{}))
	rec := httptest.NewRecorder()
	srv.MemoryProject(rec, httptest.NewRequest(http.MethodGet, "/memory/p1?tab=search", nil), "p1")
	if body := rec.Body.String(); !strings.Contains(body, "The map could not be drawn") || strings.Contains(body, "No embedded chunks") {
		t.Error("a map that failed must say so, not that there is nothing to show")
	}
}
