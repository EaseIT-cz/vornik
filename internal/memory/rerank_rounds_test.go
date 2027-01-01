package memory

import "testing"

// GitHub #1318. A round is served from earlier scores only when every candidate
// of its window has one: scores of two calls are not comparable.
func TestRerankMemo(t *testing.T) {
	var none *rerankMemo
	if _, ok := none.apply(hits(0.1), 1); ok {
		t.Error("a search outside the widening loops has no memo to apply")
	}
	none.keep(hits(0.1), 1)

	m := &rerankMemo{}
	m.keep([]SearchResult{{ChunkID: "b", Score: 0.9}, {ChunkID: "a", Score: 0.2}, {ChunkID: "tail", Score: 0.03}}, 2)
	in := []SearchResult{{ChunkID: "a", Score: 0.03}, {ChunkID: "b", Score: 0.02}, {ChunkID: "c", Score: 0.01}}
	out, ok := m.apply(in, 2)
	if !ok || out[0].ChunkID != "b" || out[0].Score != 0.9 || out[1].ChunkID != "a" || out[2] != in[2] {
		t.Errorf("want b, a by the stored scores and c untouched, got ok=%v %+v", ok, out)
	}
	if in[0].Score != 0.03 {
		t.Error("the input was changed")
	}
	if _, ok := m.apply(in, 3); ok {
		t.Error("c was never scored: the round needs a rerank")
	}
	if _, ok := m.apply([]SearchResult{{ChunkID: "tail"}}, 1); ok {
		t.Error("the tail was never scored by the model")
	}
}
