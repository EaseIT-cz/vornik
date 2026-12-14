package chat

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bedrockctltypes "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
	"github.com/rs/zerolog"
)

// Inference profiles for models Bedrock serves only through one (GitHub
// #1037; Bedrock conversion design, "Models the account can list but not
// invoke"). Bedrock refuses such a model's base ID with "on-demand
// throughput isn't supported; retry with an inference profile". The
// provider then retries once with the profile for its region group; a
// global profile only when the operator allows it, since it sends the
// prompt to any region.

// bedrockControlClient is the subset of the Bedrock control-plane client the
// provider calls: the model list and the inference-profile list.
type bedrockControlClient interface {
	ListFoundationModels(context.Context, *bedrock.ListFoundationModelsInput, ...func(*bedrock.Options)) (*bedrock.ListFoundationModelsOutput, error)
	ListInferenceProfiles(context.Context, *bedrock.ListInferenceProfilesInput, ...func(*bedrock.Options)) (*bedrock.ListInferenceProfilesOutput, error)
}

// bedrockProfileTTL bounds both the profile table and what was learned per
// model, so a retired profile is not tried forever (review 3657 F1, F2).
const bedrockProfileTTL = time.Hour

// onDemandRefusal is the part of Bedrock's refusal that triggers the retry.
// Exact: any other ValidationException is untouched, and if Bedrock rewords
// it the refusal stays a 502 (the design's drift rule).
const onDemandRefusal = "with on-demand throughput isn"

type learnedProfile struct {
	id    string // "" = no usable profile (negative cache)
	until time.Time
}

// bedrockProfiles resolves and remembers inference profiles. One per provider,
// shared by every WithModel clone.
type bedrockProfiles struct {
	client      bedrockControlClient
	region      string
	allowGlobal bool
	logger      zerolog.Logger
	now         func() time.Time

	mu         sync.Mutex
	table      map[string]string // base model ID -> chosen profile ID
	tableUntil time.Time
	warned     bool // a failed profile list is logged once per process
	learned    map[string]learnedProfile
}

// regionPrefixes is the profile prefixes for a region, narrowest first.
func regionPrefixes(region string) []string {
	switch {
	case region == "ap-northeast-1" || region == "ap-northeast-3":
		return []string{"jp.", "apac."}
	case region == "ap-southeast-2" || region == "ap-southeast-4":
		return []string{"au.", "apac."}
	case strings.HasPrefix(region, "ap-"):
		return []string{"apac."}
	case strings.HasPrefix(region, "eu-"):
		return []string{"eu."}
	case strings.HasPrefix(region, "us-"):
		return []string{"us."}
	case strings.HasPrefix(region, "ca-"):
		return []string{"ca."}
	}
	return nil
}

// chooseProfile picks, among the profile IDs that hold one model, the one
// for the region (narrowest prefix first), else global when allowed.
func chooseProfile(region string, allowGlobal bool, ids []string) string {
	for _, prefix := range regionPrefixes(region) {
		for _, id := range ids {
			if strings.HasPrefix(id, prefix) {
				return id
			}
		}
	}
	if allowGlobal {
		for _, id := range ids {
			if strings.HasPrefix(id, "global.") {
				return id
			}
		}
	}
	return ""
}

// baseModelID is the model ID in a foundation-model ARN
// (arn:aws:bedrock:<region>::foundation-model/<id>).
func baseModelID(arn string) string {
	if i := strings.LastIndex(arn, "foundation-model/"); i >= 0 {
		return arn[i+len("foundation-model/"):]
	}
	return ""
}

// profileTable returns base model ID -> chosen profile ID, read from
// ListInferenceProfiles (system-defined, every page) at most once per TTL,
// under the mutex so a wave of refusals makes one call. An error leaves an
// empty table for the TTL and is logged once per process.
func (b *bedrockProfiles) profileTable(ctx context.Context) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.table != nil && b.now().Before(b.tableUntil) {
		return b.table
	}
	candidates := map[string][]string{}
	var token *string
	for {
		out, err := b.client.ListInferenceProfiles(ctx, &bedrock.ListInferenceProfilesInput{
			TypeEquals: bedrockctltypes.InferenceProfileTypeSystemDefined,
			NextToken:  token,
		})
		if err != nil {
			if !b.warned {
				b.warned = true
				b.logger.Warn().Err(err).Str("region", b.region).
					Msg("bedrock: inference profiles could not be listed (bedrock:ListInferenceProfiles); models that need one stay unavailable")
			}
			b.table, b.tableUntil = map[string]string{}, b.now().Add(bedrockProfileTTL)
			return b.table
		}
		for _, s := range out.InferenceProfileSummaries {
			id := aws.ToString(s.InferenceProfileId)
			for _, m := range s.Models {
				if base := baseModelID(aws.ToString(m.ModelArn)); base != "" && id != "" {
					candidates[base] = append(candidates[base], id)
				}
			}
		}
		if out.NextToken == nil || *out.NextToken == "" {
			break
		}
		token = out.NextToken
	}
	table := map[string]string{}
	for base, ids := range candidates {
		if id := chooseProfile(b.region, b.allowGlobal, ids); id != "" {
			table[base] = id
		}
	}
	b.table, b.tableUntil = table, b.now().Add(bedrockProfileTTL)
	b.logger.Debug().Int("profiles", len(table)).Str("region", b.region).Msg("bedrock: inference profiles refreshed")
	return table
}

// learnedID is the profile a model was learned to need, while it is fresh.
// ok is false when nothing fresh is known.
func (b *bedrockProfiles) learnedID(model string) (id string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, found := b.learned[model]
	if !found || !b.now().Before(l.until) {
		return "", false
	}
	return l.id, true
}

// remember records what a retry found: the profile that worked, or "" when
// none did, for the TTL.
func (b *bedrockProfiles) remember(model, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.learned == nil {
		b.learned = map[string]learnedProfile{}
	}
	b.learned[model] = learnedProfile{id: id, until: b.now().Add(bedrockProfileTTL)}
}

// invocationID is the ID to send for model: a fresh learned profile, else the
// model itself.
func (b *bedrockProfiles) invocationID(model string) string {
	if b == nil {
		return model
	}
	if id, ok := b.learnedID(model); ok && id != "" {
		return id
	}
	return model
}

// retryTarget is the profile to retry model with after an on-demand refusal,
// or "" (nothing usable, or a fresh negative entry).
func (b *bedrockProfiles) retryTarget(ctx context.Context, model string) string {
	if b == nil {
		return ""
	}
	if id, ok := b.learnedID(model); ok {
		return id // "" when a retry already failed within the TTL
	}
	return b.profileTable(ctx)[model]
}

// isOnDemandRefusal reports Bedrock's "needs an inference profile" refusal.
func isOnDemandRefusal(err error) bool {
	return err != nil && strings.Contains(err.Error(), onDemandRefusal)
}

// notServedPhrases are provider answers that mean the model cannot be served
// here (not invocable on demand, not available to the account, not found).
// "This action doesn't support the model" is deliberately absent: Converse
// also says it when a request uses a feature the model lacks.
var notServedPhrases = []string{
	onDemandRefusal,
	"the provided model identifier is invalid",
	"support on-demand throughput", // "doesn't support…": the apostrophe varies
	"resourcenotfoundexception",
	"accessdeniedexception",
	"marked by provider as legacy",
	"is not allowed from unsupported countries",
}

// IsModelNotAvailable reports a provider error that says the model cannot be
// served here, for the proxy's 404 MODEL_NOT_AVAILABLE (GitHub #1037). An
// OpenAI-compatible 404 counts too.
func IsModelNotAvailable(err error) bool {
	if err == nil {
		return false
	}
	var ge *GatewayError
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return true
	}
	text := strings.ToLower(err.Error())
	for _, p := range notServedPhrases {
		if strings.Contains(text, p) {
			return true
		}
	}
	return false
}
