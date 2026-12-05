package chat

import (
	"sort"
	"sync"
	"time"
)

// Template rejections seen since start, per model (model-health breaker
// design, amendment 2026-12-05, GitHub #1014). A template rejection no longer
// counts toward a circuit, so a server whose template refuses every request
// would otherwise be invisible; the doctor reads this record. It is fed by the
// chat health gate (every in-daemon caller while the chat breaker is on) and by
// the executor's agent breaker (direct agent calls). Summed over endpoints;
// in memory until restart.

// TemplateRejection is one model's count and when the last was.
type TemplateRejection struct {
	Model string
	Count int
	Last  time.Time
}

var templateRejections struct {
	mu   sync.Mutex
	byID map[string]*TemplateRejection
}

// NoteTemplateRejection counts one template rejection for model.
func NoteTemplateRejection(model string) {
	templateRejections.mu.Lock()
	defer templateRejections.mu.Unlock()
	if templateRejections.byID == nil {
		templateRejections.byID = map[string]*TemplateRejection{}
	}
	r := templateRejections.byID[model]
	if r == nil {
		r = &TemplateRejection{Model: model}
		templateRejections.byID[model] = r
	}
	r.Count++
	r.Last = time.Now().UTC()
}

// TemplateRejections returns the record, sorted by model.
func TemplateRejections() []TemplateRejection {
	templateRejections.mu.Lock()
	defer templateRejections.mu.Unlock()
	out := make([]TemplateRejection, 0, len(templateRejections.byID))
	for _, r := range templateRejections.byID {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}
