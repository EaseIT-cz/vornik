package dispatcher

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/pipeline"
)

// GitHub #1426: the model read the body of a private key that a tool answered
// with; only the BEGIN line was removed.
func TestOutputGuard1426_TheModelSeesNoPrivateKey(t *testing.T) {
	der := make([]byte, 1200)
	if _, err := rand.Read(der); err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der}))
	asJSON, err := json.Marshal(map[string]string{"content": key + "after", "path": "deploy/tls.key"})
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{outputGuard: &outputGuardConfig{RedactHigh: true}, logger: zerolog.Nop()}
	for answer, want := range map[string]string{
		"file:\n" + key + "after": "file:\n[REDACTED:private_key_block]\nafter",
		string(asJSON):            `{"content":"[REDACTED:private_key_block]\nafter","path":"deploy/tls.key"}`,
	} {
		next := pipeline.Next[ToolCallInput, ToolOutcome](func(context.Context, ToolCallInput) (ToolOutcome, error) {
			return ToolOutcome{Result: ToolResult{Content: answer}}, nil
		})
		out, err := a.outputGuardParticipant(context.Background(), ToolCallInput{Tool: "read"}, next)
		if err != nil {
			t.Fatal(err)
		}
		if out.Content != want {
			t.Errorf("the model sees\n%s\nwant\n%s", out.Content, want)
		}
	}
}
