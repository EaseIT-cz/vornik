package config

import "testing"

// GitHub #1191: the embedder takes the setting once at start, so a reload that
// changes it must say a restart is needed.
func TestRestartOnly1191_Shortening(t *testing.T) {
	now := &Config{}
	now.Memory.EmbeddingShorten = true
	got := DiffRestartOnly(RestartOnlySnapshotOf(&Config{}), RestartOnlySnapshotOf(now))
	if len(got) != 1 || got[0].Path != "memory.embedding_shorten" {
		t.Errorf("changes = %+v, want memory.embedding_shorten", got)
	}
}
