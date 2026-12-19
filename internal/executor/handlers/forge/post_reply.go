package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/secrets"
)

// PostReplyHandler is the forge.post_reply system step: it posts the reply
// workflow's answer to a mention in the mention's own thread (GitHub #1134,
// forge-provider-design.md §10.3a). The answer goes through the review's
// publication checkpoint: the secret scan (#838) and the AI disclosure
// (Art 50(1)). The provider defuses its bot handle, so the reply cannot
// address the bot and start another (review f6f6 B1, B3).
type PostReplyHandler struct {
	resolver   ProviderResolver
	disclosure Discloser
	detector   secrets.Detector
}

// NewPostReplyHandler builds the handler.
func NewPostReplyHandler(resolver ProviderResolver, disclosure Discloser) *PostReplyHandler {
	return &PostReplyHandler{resolver: resolver, disclosure: disclosure}
}

// WithSecretsDetector sets the detector the publication checkpoint scans
// with. Without one the answer is withheld, as a review's is.
func (h *PostReplyHandler) WithSecretsDetector(d secrets.Detector) *PostReplyHandler {
	h.detector = d
	return h
}

// Name is the step's handler name.
func (h *PostReplyHandler) Name() string { return "forge.post_reply" }

// Execute posts one answer per task.
func (h *PostReplyHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	const name = "forge.post_reply"
	if h == nil || h.resolver == nil {
		return executor.SystemStepResult{}, errors.New(name + ": handler is missing required dependencies (resolver)")
	}
	if h.disclosure == nil {
		return executor.SystemStepResult{}, errors.New(name +
			": handler is missing required dependencies (disclosure) — refusing to post " +
			"an undisclosed AI-authored reply (EU AI Act Art 50(1))")
	}
	job, err := forgeJobFromTask(in.Task, name)
	if err != nil {
		return executor.SystemStepResult{}, err
	}
	if !job.IsReply() {
		return executor.SystemStepResult{}, fmt.Errorf("%s: the task's forge job is not a mention to answer (command %q)", name, job.Command)
	}
	answer := replyText(in.PrevResult)
	if answer == "" {
		return executor.SystemStepResult{}, fmt.Errorf("%s: empty answer from the prior step (expected {message|body|result|output})", name)
	}
	provider, err := h.resolver.ForgeProvider(ctx, in.Task.ProjectID)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: resolve provider: %w", name, err)
	}
	replier, ok := provider.(forgeapi.ThreadReplier)
	if !ok {
		return executor.SystemStepResult{}, fmt.Errorf("%s: the %s provider cannot answer in a thread", name, provider.Name())
	}
	// The review's checkpoint, one implementation (#838).
	checkpoint := &PostReviewHandler{detector: h.detector}
	body := checkpoint.forPublication(ctx, "reply", answer)
	body = aidisclosure.WithFooter(body, h.disclosure.PublicationNotice())
	if err := replier.ReplyInThread(ctx, job.Repo, job.Number, job.IsChangeRequest, job.ThreadID, body); err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: %w", name, err)
	}
	out, _ := json.Marshal(map[string]any{"posted": true, "number": job.Number, "thread": job.ThreadID})
	return executor.SystemStepResult{Result: out}, nil
}

// replyText is the prior step's answer: the first non-empty of body,
// message, result and output, or a bare JSON string.
func replyText(prev json.RawMessage) string {
	var in reviewInput
	if json.Unmarshal(prev, &in) == nil {
		for _, s := range []string{in.Body, in.Message, in.Result, in.Output} {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
		return ""
	}
	var s string
	if json.Unmarshal(prev, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}
