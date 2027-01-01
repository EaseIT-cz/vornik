package config

import (
	"reflect"
	"strings"
	"testing"
)

// GitHub #1192: every memory step takes its model once, at start. A reload that
// changed one said "applied" and `config show` printed the new model while the
// old one still ran. The walk covers a model setting added later.
func TestRestartOnly1192_EveryMemoryModelIsListed(t *testing.T) {
	snap := RestartOnlySnapshotOf(&Config{})
	n := 0
	WalkKeys(reflect.ValueOf(Config{}), true, func(key string, _ reflect.StructField, _ reflect.Value) {
		if !strings.HasPrefix(key, "memory.") || !strings.HasSuffix(key, "model") {
			return
		}
		n++
		if _, ok := snap[key]; !ok {
			t.Errorf("%s is not a restart-only field", key)
		}
	})
	if n < 9 {
		t.Fatalf("the walk found %d memory model settings; there are at least 9", n)
	}

	was, now := &Config{}, &Config{}
	was.Memory.Reranker.Model, now.Memory.Reranker.Model = "model-a", "model-b"
	changed := DiffRestartOnly(RestartOnlySnapshotOf(was), RestartOnlySnapshotOf(now))
	if len(changed) != 1 || changed[0].Path != "memory.reranker.model" {
		t.Errorf("changed = %+v, want only memory.reranker.model", changed)
	}
}
