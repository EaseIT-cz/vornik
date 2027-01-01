package chat

import "testing"

// Issue #1615: pinned before the dedup so a moved implementation cannot
// silently change stored llm_response_cache keys. Input: model
// "gpt-oss:20b", purpose "memory_kg_extract", system "sys", user "body".
func TestResponseCacheKeyPinned(t *testing.T) {
	got := ResponseCacheKey("gpt-oss:20b", "memory_kg_extract", []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "body"},
	})
	want := "5df8111f0ed3ec9e5febc2e44dfca50dab9a154c16e42bac2616ce357cab8759"
	if got != want {
		t.Errorf("ResponseCacheKey = %s, want pinned %s", got, want)
	}
}
