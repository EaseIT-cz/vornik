package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"vornik.io/vornik/internal/chatorigin"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/httpx/urlhost"
	"vornik.io/vornik/internal/netguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/steering"
)

// SlackInteractionParser is the transport half of the Slack button path: it
// verifies the request signature and returns the typed, trusted payload.
// Satisfied by *slack.Channel.
//
// The split is deliberate (steering-notifications-design §v1.2/2).
// internal/slack is a pure transport package with no persistence; this package
// already holds the repositories. So verification lives there and authorization
// plus the answer live here, rather than dragging repos into the transport.
type SlackInteractionParser interface {
	ParseInteraction(r *http.Request, now time.Time) (slack.Interaction, error)
}

// refusalText is returned BOTH for "no such waiting task" and for "you are not
// the operator this was addressed to".
//
// Identical wording is the point: a distinct "not authorized" would confirm the
// task exists and that somebody else owns it, turning a button anyone in the
// channel can see into an existence oracle. A bystander clicking is an expected
// event here, not an attack — the button is visible to everyone who can read
// the message.
const refusalText = "No waiting task matches that reference."

// HandleSlackInteraction serves POST /api/v1/slack/interactions — an operator
// tapping a steering button.
//
// Ack discipline: the empty 200 goes out immediately after verification and
// parsing, BEFORE authorization and before the answer is recorded. Slack allows
// three seconds and everything downstream can exceed it; the operator's
// confirmation rides response_url instead. This is the rule the event paths
// learned on 2026-07-30, when synchronous dispatch let Slack's timeout cancel
// the request context and kill an in-flight turn.
func (s *Server) HandleSlackInteraction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required")
		return
	}
	if s.slackInteractions == nil {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "slack interactions not configured")
		return
	}
	action, err := s.slackInteractions.ParseInteraction(r, time.Now())
	if err != nil {
		// Signature failure, replay, unknown workspace, or an interaction type
		// we do not serve. Never leak which.
		s.logger.Warn().Err(err).Msg("slack interaction: refused")
		respondError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid interaction")
		return
	}

	slack.WriteInteractionAck(w)

	// Detached: the ack is already written, and the work must not be bound to a
	// request context Slack is about to close.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	go func() {
		defer cancel()
		s.resolveSlackInteraction(ctx, action)
	}()
}

// resolveSlackInteraction authorizes the clicker and records the answer. Every
// outcome reaches the operator through response_url; nothing is written to the
// already-closed HTTP response.
func (s *Server) resolveSlackInteraction(ctx context.Context, action slack.Interaction) {
	if action.Admitted == nil || !action.Admitted() {
		s.postInteractionReply(ctx, action.ResponseURL, refusalText, false)
		return
	}
	if strings.HasPrefix(action.ActionValue, conversation.MissionButton) {
		if s.slackMissionPress == nil {
			s.postInteractionReply(ctx, action.ResponseURL, "Missions are switched off.", false)
		} else if refusal := s.slackMissionPress(ctx, action); refusal != "" {
			s.postInteractionReply(ctx, action.ResponseURL, refusal, false)
		}
		return
	}
	choice, ok := parseSteerAction(action.ActionValue)
	if !ok {
		s.postInteractionReply(ctx, action.ResponseURL, refusalText, false)
		return
	}
	if s.taskRepo == nil || s.slackQuestions == nil {
		s.postInteractionReply(ctx, action.ResponseURL, "Task control isn't available.", false)
		return
	}
	taskID := choice.TaskID
	task, err := s.taskRepo.Get(ctx, taskID)
	if err != nil || task == nil {
		s.postInteractionReply(ctx, action.ResponseURL, refusalText, false)
		return
	}
	if !s.slackClickerMayAnswer(ctx, task, action.UserID) {
		// Same text as an unknown task — see refusalText.
		s.postInteractionReply(ctx, action.ResponseURL, refusalText, false)
		return
	}

	checkpointID := ""
	if task.OpenCheckpointID != nil {
		checkpointID = *task.OpenCheckpointID
	}
	if checkpointID != "" && !choice.IsFor(checkpointID) {
		s.postInteractionReply(ctx, action.ResponseURL, steering.OlderQuestion, false)
		return
	}

	// Resolve the button's positional index to an option ID here, on the
	// adapter. steering.Answerer takes an ID precisely so no numbering
	// convention reaches shared code.
	optionID, err := s.slackOptionIDAt(ctx, taskID, choice.Option)
	if errors.Is(err, steering.ErrUnknownOption) {
		s.postInteractionReply(ctx, action.ResponseURL, "This button is from an older prompt.", false)
		return
	}

	var res steering.AnswerResult
	if err == nil {
		res, err = steering.NewAnswerer(s.slackQuestions, s.taskRepo, s.rescheduler, s.cancelTeardown()).
			Answer(ctx, steering.AnswerRequest{
				TaskID:       taskID,
				CheckpointID: checkpointID,
				OptionID:     optionID,
				AuthorID:     "slack:" + action.UserID,
				Source:       "slack_button",
			})
	}
	switch {
	case errors.Is(err, steering.ErrCheckpointNotChatAnswerable):
		// Budget / taint-review checkpoints carry their own authorization, and a
		// restricted one is withheld; enforced inside the primitive so every
		// channel inherits it.
		s.postInteractionReply(ctx, action.ResponseURL,
			"This decision has to be made in the web UI.", false)
		return
	case errors.Is(err, steering.ErrNoOpenCheckpoint), errors.Is(err, steering.ErrUnknownOption):
		s.postInteractionReply(ctx, action.ResponseURL, "This decision was already handled.", false)
		return
	case err != nil:
		s.logger.Error().Err(err).Str("taskId", taskID).Msg("slack interaction: answer failed")
		s.postInteractionReply(ctx, action.ResponseURL, "Could not record your choice.", false)
		return
	}
	if res.AlreadyHandled {
		s.postInteractionReply(ctx, action.ResponseURL, "This decision was already handled.", false)
		return
	}
	// Replace the prompt in place: buttons gone, choice shown. Visible to the
	// channel, mirroring Telegram's markSteerRecorded, so the question visibly
	// stops looking unanswered.
	s.postInteractionReply(ctx, action.ResponseURL, res.Recorded(), true)
}

// slackClickerMayAnswer applies §3a: the clicker must be the operator this
// checkpoint was addressed to.
//
// The Slack sender allowlist is NOT sufficient — it authorizes use of the bot,
// not steering somebody else's task. A button is visible to everyone who can
// read the channel, so without this any allow-listed member could resolve
// another operator's decision and the lead would proceed on it silently.
func (s *Server) slackClickerMayAnswer(ctx context.Context, task *persistence.Task, clickerID string) bool {
	return clickerID != "" && chatorigin.StartedBy(ctx, task, s.taskRepo, s.chatAuditRepo, "slack:"+clickerID)
}

// slackOptionIDAt maps the button's positional index to the option's stable id.
func (s *Server) slackOptionIDAt(ctx context.Context, taskID string, idx int) (string, error) {
	cp, err := s.slackQuestions.GetOpenCheckpoint(ctx, taskID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return "", err
	}
	if cp == nil || len(cp.Metadata) == 0 {
		return "", steering.ErrUnknownOption
	}
	if !steering.ChatAnswerable(cp.Metadata) {
		return "", steering.ErrCheckpointNotChatAnswerable
	}
	var meta struct {
		Options []struct {
			ID string `json:"id"`
		} `json:"options"`
	}
	if err := json.Unmarshal(cp.Metadata, &meta); err != nil || idx < 0 || idx >= len(meta.Options) {
		return "", steering.ErrUnknownOption
	}
	return meta.Options[idx].ID, nil
}

// parseSteerAction reads an option button's value.
func parseSteerAction(value string) (steering.Choice, bool) {
	rest, found := strings.CutPrefix(value, steering.ChoicePrefix)
	if !found {
		return steering.Choice{}, false
	}
	return steering.ParseChoice(rest)
}

// slackReplyClient posts to response_url. It refuses private addresses, also
// after a redirect. A variable so a test can record the reply.
var slackReplyClient = netguard.NewGuardedClient(10 * time.Second)

// postInteractionReply sends the outcome to Slack's response_url. replace=true
// swaps the original message (dropping the buttons); false posts an ephemeral
// note visible only to the clicker, which is what refusals use so a bystander's
// tap never disturbs a prompt others still need.
//
// response_url expires after ~30 minutes; a failure here is logged and dropped,
// leaving the prompt looking unanswered — the pre-existing staleness, not a new
// failure mode.
func (s *Server) postInteractionReply(ctx context.Context, responseURL, text string, replace bool) {
	if strings.TrimSpace(responseURL) == "" {
		return
	}
	// response_url arrives INSIDE the interaction payload, so it is attacker-
	// chosen data that we then POST to. ParseInteraction already HMAC-verifies
	// the payload against the signing secret (and enforces a replay window), so
	// forging one means holding the secret — but that is authentication, not
	// authorization of the destination, and it is the only thing standing
	// between this and an SSRF that also exfiltrates the reply text.
	//
	// Slack always issues response_url on its own host, so pinning it costs
	// nothing and removes the class. Flagged as go/request-forgery (critical) on
	// the public CE repo, correctly: the taint is real even though reaching it
	// requires the secret.
	if !isSlackResponseURL(responseURL) {
		s.logger.Warn().Str("response_host", urlhost.Of(responseURL)).
			Msg("slack interaction: refusing to post to a non-Slack response_url")
		return
	}
	payload := map[string]any{"text": text}
	if replace {
		payload["replace_original"] = true
	} else {
		payload["response_type"] = "ephemeral"
		payload["replace_original"] = false
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := slackReplyClient.Do(req)
	if err != nil {
		// Who holds the address can post to the chat (#1404).
		s.logger.Warn().Err(urlhost.RedactError(err)).Msg("slack interaction: response_url post failed")
		return
	}
	_ = resp.Body.Close()
}

// slackResponseHost is the only host Slack issues interaction response_urls on.
// Kept as an exact match rather than a suffix test: a suffix check on
// "slack.com" would accept "slack.com.evil.tld", which is the usual way this
// mitigation is written wrong.
const slackResponseHost = "hooks.slack.com"

// isSlackResponseURL reports whether u is an https URL on Slack's response host.
// Scheme is checked too — an http:// response_url would put the reply text on
// the wire in clear, and Slack never issues one.
func isSlackResponseURL(u string) bool {
	parsed, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return false
	}
	if parsed.Scheme != "https" {
		return false
	}
	// Hostname() strips any :port and the [] of an IPv6 literal, and userinfo
	// lives in parsed.User — so "https://hooks.slack.com@evil.tld/x" yields
	// "evil.tld" here rather than being mistaken for the allowed host.
	return strings.EqualFold(parsed.Hostname(), slackResponseHost)
}
