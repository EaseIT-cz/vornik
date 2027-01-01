package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/secrets"
)

// The title and text a mission's task wrote for its own draft (GitHub #1300;
// missions design 10.15).

const (
	maxDraftTitle = 100  // characters
	maxDraftText  = 8000 // characters
)

// WithSecretsDetector lets a mission's draft carry the description its task
// wrote; without a detector the draft says only which issue it is for.
func (h *OpenChangeRequestHandler) WithSecretsDetector(d secrets.Detector) *OpenChangeRequestHandler {
	h.detector = d
	return h
}

// WithUsage lets a mission's draft name the models that worked on it.
func (h *OpenChangeRequestHandler) WithUsage(u executor.ModelUsageReader) *OpenChangeRequestHandler {
	h.usage = u
	return h
}

// modelsLine names the models that did the work and that checked it (GitHub #1306).
func (h *OpenChangeRequestHandler) modelsLine(ctx context.Context, in executor.SystemStepInput) string {
	if h.usage == nil {
		return ""
	}
	who, err := executor.WhoWorked(ctx, h.usage, in.Task.ID, in.Workflow)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Str("task_id", in.Task.ID).Msg("forge.open_change_request: the draft does not name the models: the ledger could not be read")
	}
	if who == "" {
		return ""
	}
	return "\n\nModels: " + inertMarkdown(who)
}

// draftText is the title and the text of the change request, and the message of
// the commit the daemon makes of a mission's uncommitted work ("" is the usual one).
func (h *OpenChangeRequestHandler) draftText(ctx context.Context, in executor.SystemStepInput, job forgeapi.ForgeJob) (title, body, commit string) {
	if job.Kind == forgeapi.KindMission && job.Provider == forgeapi.ProviderGitLab {
		// GitLab looks for "Closes #1" in the raw text, a code block included,
		// and can put the title into the merge commit (GitHub #1137).
		job.Title, job.Body = inertOn(job.Provider, job.Title), inertOn(job.Provider, job.Body)
	}
	title, body = titleForJob(job), bodyForJob(job)
	if job.Kind != forgeapi.KindMission || in.Step == nil || in.Step.DescriptionFrom == "" {
		return title, body, ""
	}
	var result struct {
		ChangeRequest struct {
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"change_request"`
	}
	_ = json.Unmarshal(in.StepResults[in.Step.DescriptionFrom], &result) // a result of another shape has no title
	ownTitle := h.publishable(job.Provider, strings.Join(strings.Fields(result.ChangeRequest.Title), " "), maxDraftTitle)
	ownText := h.publishable(job.Provider, result.ChangeRequest.Text, maxDraftText)
	if ownTitle == "" || ownText == "" {
		zerolog.Ctx(ctx).Warn().Str("step", in.Step.DescriptionFrom).Bool("detector", h.detector != nil).
			Msg("forge.open_change_request: no usable description from the step; the draft gets the usual text")
		return title, body, ""
	}
	// Models like to repeat the title as the text's heading (seen on draft #1302).
	if first, rest, _ := strings.Cut(ownText, "\n"); strings.TrimSpace(strings.TrimLeft(first, "# ")) == ownTitle && strings.TrimSpace(rest) != "" {
		ownText = strings.TrimSpace(rest)
	}
	if job.IsRound() {
		return ownTitle, forgeapi.RoundMarker + "\n_A Vornik mission worked on the open comments and failed checks here and pushed the result; a model wrote the description below. Read the change before you merge it._\n\n**" +
			strings.ReplaceAll(ownTitle, "*", "") + "**\n\n" + ownText, ownTitle
	}
	refs := fmt.Sprintf("Refs #%d", job.Number)
	return ownTitle, refs + ".\n\n_A Vornik mission opened this draft, and a model wrote the description below. Read the change before you merge it._\n\n" + ownText,
		ownTitle + "\n\n" + refs
}

// publishable is a model's text with its secrets masked, without effect on the
// forge, cut at limit characters. Masked first: the added spaces would hide a secret.
func (h *OpenChangeRequestHandler) publishable(provider, text string, limit int) string {
	if h.detector == nil {
		return ""
	}
	text = string(secrets.Redact([]byte(text), publicationFindings(h.detector, text)))
	runes := []rune(strings.TrimSpace(inertOn(provider, text)))
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return string(runes)
}

// Each rule adds one space between its two groups.
var inertRules = []*regexp.Regexp{
	regexp.MustCompile(`(#)(\d)`),           // an issue
	regexp.MustCompile(`((?i:\bGH-))(\d)`),  // an issue
	regexp.MustCompile(`(@)([\pL\pN_])`),    // a person or a team
	regexp.MustCompile(`(:)(//)`),           // an address
	regexp.MustCompile(`((?i:\bwww))(\.)`),  // an address
	regexp.MustCompile(`(\])([(\[:])`),      // a link, a picture or its target
	regexp.MustCompile(`(<)([\pL/!?])`),     // HTML
	regexp.MustCompile(`(&)(#?[\pL\pN]+;)`), // a character written as its name
}

// gitLabRules are the references only GitLab has (docs.gitlab.com/user/markdown/).
var gitLabRules = []*regexp.Regexp{
	regexp.MustCompile(`(!)(\d)`),                         // a merge request
	regexp.MustCompile(`((?i:\bGL-))(\d)`),                // an issue
	regexp.MustCompile(`(\[)((?i:[a-z][a-z_]*):[^\s\]])`), // [issue:1], [work_item:1]
}

// inertOn is inertMarkdown with the references of the forge the text goes to.
func inertOn(provider, text string) string {
	text = inertMarkdown(text)
	if provider == forgeapi.ProviderGitLab {
		for _, rule := range gitLabRules {
			text = rule.ReplaceAllString(text, "$1 $2")
		}
	}
	return text
}

// inertMarkdown takes from a text every way to act on a forge: to close or
// name an issue, to name a person, to link, to load a picture, to hide a part.
// It only drops invisible characters and then adds spaces.
func inertMarkdown(text string) string {
	text = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "�"))
	for _, rule := range inertRules {
		text = rule.ReplaceAllString(text, "$1 $2")
	}
	return text
}
