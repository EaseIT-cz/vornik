package chat

import (
	"context"
	"testing"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// GitHub #1330, found at review: a request with tools and an answer schema got
// marks in the conversation on Bedrock only. Nothing reads what they write.
func TestBedrock1330_AnAnswerSchemaGetsTheSystemMarkOnly(t *testing.T) {
	auto := func(ctx context.Context) context.Context {
		return WithRequestCacheStrategy(ctx, &CacheStrategy{Mode: CacheModeAuto})
	}
	ctx, tools := auto(schemaCtx1263("")), []Tool{{Type: "function", Function: ToolFunction{Name: "t"}}}
	for _, stream := range []bool{false, true} {
		c := &answeringBedrock1266{content: []bedrocktypes.ContentBlock{answerBlock1266(true)}}
		p := &BedrockProvider{model: "us.anthropic.claude-opus-4-7", client: c}
		var err error
		if stream {
			_, err = p.CompleteWithToolsStream(ctx, conversation1234(1), tools, nil)
		} else {
			_, err = p.CompleteWithTools(ctx, conversation1234(1), tools)
		}
		if err != nil {
			t.Fatal(err)
		}
		if !hasSystemCachePoint(c.in.System) {
			t.Errorf("stream=%v: the system prompt lost its mark", stream)
		}
		for i, m := range c.in.Messages {
			for _, b := range m.Content {
				if _, ok := b.(*bedrocktypes.ContentBlockMemberCachePoint); ok {
					t.Errorf("stream=%v: message %d is marked", stream, i)
				}
			}
		}
	}

	// Without a schema the conversation is marked, as before.
	in, err := (&BedrockProvider{model: "us.anthropic.claude-opus-4-7"}).buildConverseInput(auto(context.Background()), conversation1234(1), tools)
	if err != nil {
		t.Fatal(err)
	}
	last := in.Messages[len(in.Messages)-1].Content
	if _, ok := last[len(last)-1].(*bedrocktypes.ContentBlockMemberCachePoint); !ok {
		t.Error("a request with tools and no schema lost the mark on its last message")
	}
}
