package chat

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bedrockctltypes "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/rs/zerolog"
)

// GitHub #1037 (found 2026-12-06 in production: 78 of 151 listed models
// answered 502; the daemon's log showed ~42 Bedrock refusals asking for an
// inference profile, plus variant, provisioned-only and legacy IDs in the
// list). Regression tests at: unit, on the provider and the catalogue.

const refusalText = "Invocation of model ID anthropic.claude-opus-5 with on-demand throughput isn’t supported. Retry your request with the ID or ARN of an inference profile that contains this model."

// fakeControl serves ListInferenceProfiles in pages and ListFoundationModels.
type fakeControl struct {
	pages     [][]bedrockctltypes.InferenceProfileSummary
	models    []bedrockctltypes.FoundationModelSummary
	err       error
	listCalls int
}

func (f *fakeControl) ListInferenceProfiles(_ context.Context, in *bedrock.ListInferenceProfilesInput, _ ...func(*bedrock.Options)) (*bedrock.ListInferenceProfilesOutput, error) {
	f.listCalls++
	if f.err != nil {
		return nil, f.err
	}
	page := 0
	if in.NextToken != nil {
		page = int((*in.NextToken)[0] - '0')
	}
	out := &bedrock.ListInferenceProfilesOutput{InferenceProfileSummaries: f.pages[page]}
	if page+1 < len(f.pages) {
		out.NextToken = aws.String(string(rune('0' + page + 1)))
	}
	return out, nil
}

func (f *fakeControl) ListFoundationModels(context.Context, *bedrock.ListFoundationModelsInput, ...func(*bedrock.Options)) (*bedrock.ListFoundationModelsOutput, error) {
	return &bedrock.ListFoundationModelsOutput{ModelSummaries: f.models}, nil
}

func profileSummary(id string, models ...string) bedrockctltypes.InferenceProfileSummary {
	s := bedrockctltypes.InferenceProfileSummary{InferenceProfileId: aws.String(id)}
	for _, m := range models {
		s.Models = append(s.Models, bedrockctltypes.InferenceProfileModel{ModelArn: aws.String("arn:aws:bedrock:eu-central-1::foundation-model/" + m)})
	}
	return s
}

func TestChooseProfile_RegionalFirstGlobalOnOptIn_1037(t *testing.T) {
	ids := []string{"global.m", "apac.m", "jp.m", "eu.m", "us.m"}
	for region, want := range map[string]string{
		"ap-northeast-1": "jp.m", "ap-southeast-1": "apac.m", "eu-central-1": "eu.m", "us-east-1": "us.m",
	} {
		if got := chooseProfile(region, false, ids); got != want {
			t.Errorf("%s: %q, want %q", region, got, want)
		}
	}
	if got := chooseProfile("eu-central-1", false, []string{"global.m", "us.m"}); got != "" {
		t.Errorf("no regional profile, global not allowed: %q, want none", got)
	}
	if got := chooseProfile("eu-central-1", true, []string{"global.m", "us.m"}); got != "global.m" {
		t.Errorf("global allowed: %q", got)
	}
	if got := chooseProfile("ap-southeast-2", false, []string{"apac.m", "au.m"}); got != "au.m" {
		t.Errorf("au. beats apac.: %q", got)
	}
}

func TestProfileTable_PagesOptInAndWarnOnce_1037(t *testing.T) {
	ctl := &fakeControl{pages: [][]bedrockctltypes.InferenceProfileSummary{
		{profileSummary("eu.anthropic.claude-opus-5", "anthropic.claude-opus-5")},
		{profileSummary("global.openai.gpt-6", "openai.gpt-6")},
	}}
	b := &bedrockProfiles{client: ctl, region: "eu-central-1", now: time.Now}
	table := b.profileTable(context.Background())
	if table["anthropic.claude-opus-5"] != "eu.anthropic.claude-opus-5" || table["openai.gpt-6"] != "" || ctl.listCalls != 2 {
		t.Fatalf("table %v after %d calls: want the second page read and global left out", table, ctl.listCalls)
	}
	b.profileTable(context.Background())
	if ctl.listCalls != 2 {
		t.Fatalf("a fresh table must not be read again: %d calls", ctl.listCalls)
	}
	g := &bedrockProfiles{client: &fakeControl{pages: ctl.pages}, region: "eu-central-1", allowGlobal: true, now: time.Now}
	if g.profileTable(context.Background())["openai.gpt-6"] != "global.openai.gpt-6" {
		t.Fatal("global allowed: the global profile must be used")
	}
	var logs bytes.Buffer
	denied := &bedrockProfiles{client: &fakeControl{err: errors.New("AccessDeniedException")}, region: "eu-central-1", logger: zerolog.New(&logs), now: time.Now}
	if len(denied.profileTable(context.Background())) != 0 {
		t.Fatal("a failed list gives an empty table")
	}
	denied.tableUntil = time.Time{} // force a re-read
	denied.profileTable(context.Background())
	if strings.Count(logs.String(), "could not be listed") != 1 {
		t.Fatalf("the permission warning must be logged once per process: %q", logs.String())
	}
}

// profileRuntime refuses a base ID with the on-demand message and answers a
// profile ID.
type profileRuntime struct{ ids []string }

func (r *profileRuntime) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	id := aws.ToString(in.ModelId)
	r.ids = append(r.ids, id)
	if !strings.HasPrefix(id, "eu.") {
		return nil, &smithy.GenericAPIError{Code: "ValidationException", Message: refusalText}
	}
	return &bedrockruntime.ConverseOutput{
		Output: &bedrocktypes.ConverseOutputMemberMessage{Value: bedrocktypes.Message{
			Role: bedrocktypes.ConversationRoleAssistant, Content: []bedrocktypes.ContentBlock{&bedrocktypes.ContentBlockMemberText{Value: "ok"}},
		}},
		StopReason: bedrocktypes.StopReasonEndTurn,
	}, nil
}

func (r *profileRuntime) ConverseStream(context.Context, *bedrockruntime.ConverseStreamInput, ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error) {
	return nil, errors.New("not used")
}

func TestBedrockComplete_RetriesThroughTheProfile_1037(t *testing.T) {
	rt := &profileRuntime{}
	ctl := &fakeControl{pages: [][]bedrockctltypes.InferenceProfileSummary{{profileSummary("eu.anthropic.claude-opus-5", "anthropic.claude-opus-5")}}}
	p := &BedrockProvider{model: "anthropic.claude-opus-5", region: "eu-central-1", client: rt,
		profiles: &bedrockProfiles{client: ctl, region: "eu-central-1", now: time.Now}}
	resp, err := p.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}})
	if err != nil || resp == nil {
		t.Fatalf("retry through the profile: %v", err)
	}
	if strings.Join(rt.ids, ",") != "anthropic.claude-opus-5,eu.anthropic.claude-opus-5" {
		t.Fatalf("calls %v, want the base ID refused then the profile", rt.ids)
	}
	if _, err := p.Complete(context.Background(), []Message{{Role: "user", Content: "again"}}); err != nil {
		t.Fatal(err)
	}
	if rt.ids[2] != "eu.anthropic.claude-opus-5" {
		t.Fatalf("a learned profile is sent first: %v", rt.ids)
	}

	// No usable profile: one call per TTL, the refusal returned and classified.
	rt2 := &profileRuntime{}
	q := &BedrockProvider{model: "anthropic.claude-opus-5", region: "eu-central-1", client: rt2,
		profiles: &bedrockProfiles{client: &fakeControl{pages: [][]bedrockctltypes.InferenceProfileSummary{{}}}, region: "eu-central-1", now: time.Now}}
	_, err = q.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}})
	if err == nil || !IsModelNotAvailable(err) || len(rt2.ids) != 1 {
		t.Fatalf("no profile: err %v after %d calls, want one call and a not-available refusal", err, len(rt2.ids))
	}
}

func TestBedrockCatalog_ListsOnlyInvocableModels_1037(t *testing.T) {
	text := []bedrockctltypes.ModelModality{bedrockctltypes.ModelModalityText}
	sum := func(id string, types []bedrockctltypes.InferenceType, legacy bool) bedrockctltypes.FoundationModelSummary {
		s := bedrockctltypes.FoundationModelSummary{ModelId: aws.String(id), InputModalities: text, OutputModalities: text, InferenceTypesSupported: types}
		if legacy {
			s.ModelLifecycle = &bedrockctltypes.FoundationModelLifecycle{Status: bedrockctltypes.FoundationModelLifecycleStatusLegacy}
		}
		return s
	}
	od := []bedrockctltypes.InferenceType{bedrockctltypes.InferenceTypeOnDemand}
	prov := []bedrockctltypes.InferenceType{bedrockctltypes.InferenceTypeProvisioned}
	profileOnly := []bedrockctltypes.InferenceType{"INFERENCE_PROFILE"}
	ctl := &fakeControl{
		models: []bedrockctltypes.FoundationModelSummary{
			sum("amazon.nova-micro-v1:0", od, false),
			sum("amazon.nova-micro-v1:0:24k", prov, false),
			sum("anthropic.claude-opus-5", profileOnly, false),
			sum("openai.gpt-6", profileOnly, false),
			sum("anthropic.claude-3-old", od, true),
		},
		pages: [][]bedrockctltypes.InferenceProfileSummary{{profileSummary("eu.anthropic.claude-opus-5", "anthropic.claude-opus-5")}},
	}
	p := &BedrockProvider{region: "eu-central-1", liveCatalog: &bedrockLiveCatalog{client: ctl, ttl: time.Hour},
		profiles: &bedrockProfiles{client: ctl, region: "eu-central-1", now: time.Now}}
	models, err := p.fetchLiveCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "amazon.nova-micro-v1:0,anthropic.claude-opus-5" {
		t.Fatalf("listed %v, want on-demand and the profile-backed model only", ids)
	}
}

func TestIsModelNotAvailable_1037(t *testing.T) {
	for msg, want := range map[string]bool{
		refusalText: true,
		"ValidationException: The provided model identifier is invalid.":                                           true,
		"ResourceNotFoundException: Model not found.":                                                              true,
		"ResourceNotFoundException: Access denied. This Model is marked by provider as Legacy":                     true,
		"ValidationException: The provided model doesn’t support on-demand throughput.":                            true,
		"ValidationException: Access to Meta Llama models is not allowed from unsupported countries":               true,
		"ValidationException: This action doesn't support the model that you provided. Try again with a supported": false,
		"ValidationException: messages: too long":                                                                  false,
	} {
		if got := IsModelNotAvailable(errors.New(msg)); got != want {
			t.Errorf("%q: %v, want %v", msg, got, want)
		}
	}
	if !IsModelNotAvailable(&GatewayError{Status: 404, Message: "NOT_FOUND"}) {
		t.Error("an OpenAI-compatible 404 is not available")
	}
}
