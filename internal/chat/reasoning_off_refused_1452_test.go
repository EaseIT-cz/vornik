package chat

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/smithy-go"
	"github.com/rs/zerolog"
)

// GitHub #1452: Bedrock's gpt-oss-120b takes reasoning_effort but refuses
// "none", in a message that names the field. One call at off (the model's
// setting, #1017) made the daemon drop the field for every caller of that model
// until restart. The knowledge graph's own "low" was lost, and 2,573 of 4,660
// of its answers were cut off while the model was still thinking. A refused
// level counts against that level only.

const refusal1452 = "The model returned the following errors: reasoning_effort: bad value"

// step1452 is one call: its level, and what the model was sent for it.
type step1452 struct {
	level string
	want  []string
}

var models1452 = map[string]struct {
	takes []string // "" is a request without a level
	steps []step1452
}{
	"takes levels but not off": {[]string{"", "low", "high"}, []step1452{
		{"off", []string{"none", "-"}},
		{"low", []string{"low"}},
		{"high", []string{"high"}},
		{"off", []string{"-"}}, // remembered
	}},
	"does not take medium": {[]string{"", "low", "high"}, []step1452{
		{"medium", []string{"medium", "low"}},
		{"high", []string{"high"}},
		{"medium", []string{"low"}},
	}},
	"does not take the field": {[]string{""}, []step1452{
		{"off", []string{"none", "-"}},
		{"low", []string{"low", "-"}},
		{"high", []string{"high", "medium", "-"}},
		{"high", []string{"-"}},
		{"low", []string{"-"}},
	}},
}

func TestReasoning1452_ARefusedLevelKeepsTheOthers(t *testing.T) {
	for name, tc := range models1452 {
		for _, stream := range []bool{false, true} {
			resetReasoning1259()
			url, bodies := wire1259(t, okChat1259, func(b map[string]any) (int, string) {
				if e, _ := b["reasoning_effort"].(string); !slices.Contains(tc.takes, e) {
					return 400, `{"error":{"message":"` + refusal1452 + `"}}`
				}
				return 0, ""
			})
			c := NewClient(url, "k", "m")
			seen := 0
			for i, s := range tc.steps {
				var err error
				if stream {
					_, err = c.CompleteWithToolsStream(ctx1259(s.level, 0), hi1259, nil, nil)
				} else {
					_, err = c.Complete(ctx1259(s.level, 0), hi1259)
				}
				got := sent1259(bodies())[seen:]
				seen += len(got)
				if err != nil || !reflect.DeepEqual(got, s.want) {
					t.Errorf("a model that %s, stream=%v, call %d at %s: sent %v (err %v), want %v", name, stream, i+1, s.level, got, err, s.want)
				}
			}
		}
	}
}

var errAccepted1452 = errors.New("accepted")

type bedrock1452 struct{ takes, sent []string }

func (c *bedrock1452) answer(effort string) error {
	if !slices.Contains(c.takes, effort) {
		c.sent = append(c.sent, effort)
		return &smithy.GenericAPIError{Code: "ValidationException", Message: refusal1452}
	}
	if effort == "" {
		effort = "-"
	}
	c.sent = append(c.sent, effort)
	return errAccepted1452
}

func (c *bedrock1452) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	if in.AdditionalModelRequestFields == nil {
		return nil, c.answer("")
	}
	return nil, c.answer(effortOf(in.AdditionalModelRequestFields))
}

func (c *bedrock1452) ConverseStream(_ context.Context, in *bedrockruntime.ConverseStreamInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error) {
	if in.AdditionalModelRequestFields == nil {
		return nil, c.answer("")
	}
	return nil, c.answer(effortOf(in.AdditionalModelRequestFields))
}

func TestReasoning1452_OnBedrockToo(t *testing.T) {
	for name, tc := range models1452 {
		for _, stream := range []bool{false, true} {
			resetReasoning1259()
			fake := &bedrock1452{takes: tc.takes}
			p := &BedrockProvider{model: "openai.gpt-oss-120b-1:0", region: "us-east-1", client: fake}
			for i, s := range tc.steps {
				fake.sent = nil
				ctx, in := ctx1259(s.level, 0), &bedrockruntime.ConverseInput{}
				applyReasoningEffort(ctx, in)
				var err error
				if stream {
					_, err = p.converseStreamWithReasoning(ctx, &bedrockruntime.ConverseStreamInput{AdditionalModelRequestFields: in.AdditionalModelRequestFields})
				} else {
					_, err = p.converseWithReasoning(ctx, in)
				}
				if !errors.Is(err, errAccepted1452) || !reflect.DeepEqual(fake.sent, s.want) {
					t.Errorf("a model that %s, stream=%v, call %d at %s: sent %v (err %v), want %v", name, stream, i+1, s.level, fake.sent, err, s.want)
				}
			}
		}
	}
}

// Each refused level is logged once, by name, with what is sent instead and
// what the model said. A refused max takes xhigh with it.
func TestReasoning1452_ADroppedLevelIsLoggedOnceByName(t *testing.T) {
	resetReasoning1259()
	var out bytes.Buffer
	log := zerolog.New(&out)
	for range 2 {
		for _, level := range []string{"off", "max", "medium", "low"} {
			if !learnReasoningRefusal(log, "e", "m", level, refusal{text: refusal1452}) {
				t.Fatalf("%s: not read as a refusal", level)
			}
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("%d lines, want one for each level:\n%s", len(lines), out.String())
	}
	for i, want := range []string{`"reasoning":"off","sent_instead":"no level"`, `"reasoning":"xhigh","sent_instead":"high"`, `"reasoning":"max","sent_instead":"high"`, `"reasoning":"medium","sent_instead":"low"`, `"reasoning":"low","sent_instead":"no level"`} {
		if !strings.Contains(lines[i], want) || !strings.Contains(lines[i], refusal1452) {
			t.Errorf("line %d: %s, want %s", i+1, lines[i], want)
		}
	}
}
