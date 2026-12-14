package persistence

import (
	"encoding/json"
	"testing"
)

// GitHub #1029: the detail is a JSON object Postgres JSONB accepts, and
// quotes and newlines in the text survive.
func TestAuditDetail_IsAJSONObject_1029(t *testing.T) {
	for _, text := range []string{"key akey_1", "", `a "quoted" value`, "two\nlines"} {
		var got map[string]string
		if err := json.Unmarshal([]byte(AuditDetail(text)), &got); err != nil || got["detail"] != text {
			t.Fatalf("AuditDetail(%q) = %s (%v)", text, AuditDetail(text), err)
		}
	}
}
