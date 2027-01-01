package api

// The reply tool (GitHub #1114 part 2; push design, amendment 2026-12-15,
// change 2): a client answers its own waiting task. The checks run in
// order and every refusal comes before any write. Rule: nothing before the
// ownership check reads the task's status or checkpoint, and nothing after
// it runs for a task that is not the calling key's, so no refusal names a
// status, question or checkpoint id of another key's task. A new check that
// reads task state goes after the ownership check.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskanswer"
	"vornik.io/vornik/internal/taskcancel"
)

// companionReplyMaxChars bounds reply's text: a spoken answer is a
// sentence, and it stays well under taskanswer's 64 KiB cut.
const companionReplyMaxChars = 4000

type replyArgs struct {
	TaskID       string `json:"task_id"`
	Text         string `json:"text"`
	CheckpointID string `json:"checkpoint_id"`
}

func companionReplyToolDef() mcpToolDef {
	return mcpToolDef{
		Name: "reply",
		Description: "Answer a question your own task asked (status shows it as open_question; an input-required push names it), " +
			"and resume the task; \"abort\" to a question that offers it ends the task. Only for a task this key started with delegate and that is waiting for input; " +
			"approvals are given on the paired phone, not here. Pass checkpoint_id to make sure you answer the question you saw.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task_id":       map[string]any{"type": "string"},
				"text":          map[string]any{"type": "string", "maxLength": companionReplyMaxChars, "description": "The answer, 1 to 4000 characters."},
				"checkpoint_id": map[string]any{"type": "string", "description": "Optional: the question being answered; refused with QUESTION_CHANGED if the task now asks another."},
			},
			"required": []string{"task_id", "text"},
		},
	}
}

// normalise trims the arguments and refuses missing or over-long ones.
func (a *replyArgs) normalise() error {
	a.TaskID = strings.TrimSpace(a.TaskID)
	a.Text = strings.TrimSpace(a.Text)
	a.CheckpointID = strings.TrimSpace(a.CheckpointID)
	switch {
	case a.TaskID == "":
		return errors.New("task_id is required")
	case a.Text == "":
		return errors.New("text is required")
	case utf8.RuneCountInString(a.Text) > companionReplyMaxChars:
		return fmt.Errorf("text is longer than %d characters", companionReplyMaxChars)
	}
	return nil
}

// replyOpenCheckpoint reads the open checkpoint once (it serves the
// identity check, the class check and the write) and returns its id and
// metadata, empty for a park without a question. Only ever called for the
// key's own task.
func (s *Server) replyOpenCheckpoint(ctx context.Context, taskID, want string) (string, json.RawMessage, error) {
	cp, err := s.taskMessageRepo.GetOpenCheckpoint(ctx, taskID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return "", nil, errors.New("the task's question could not be read")
	}
	openID := ""
	if cp != nil {
		openID = cp.ID
	}
	if want != "" && want != openID {
		if openID == "" {
			return "", nil, errors.New("QUESTION_CHANGED: the task has no open question")
		}
		return "", nil, fmt.Errorf("QUESTION_CHANGED: the task's open question is %s", openID)
	}
	if cp != nil && (IsBudgetCheckpoint(cp.Metadata) || IsTaintReviewCheckpoint(cp.Metadata)) {
		return "", nil, errors.New("OPERATOR_DECISION: this question needs the operator; answer it in the console")
	}
	if cp == nil {
		return "", nil, nil
	}
	return openID, cp.Metadata, nil
}

func (s *Server) companionToolReply(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if s.taskRepo == nil || s.taskMessageRepo == nil {
		return "", errors.New("task conversation not wired on this daemon")
	}
	var args replyArgs
	if err := decodeToolArgs("reply", raw, &args); err != nil {
		return "", err
	}
	if err := args.normalise(); err != nil {
		return "", err
	}
	task, err := s.taskRepo.Get(ctx, args.TaskID)
	notFound := fmt.Errorf("task %s not found", args.TaskID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return "", notFound
		}
		return "", errors.New("the task could not be read")
	}
	// Ownership first: the creating key only (narrower than cancel's
	// project scope), and the same text as an unknown id.
	if task.CreatedByAPIKeyID == nil || *task.CreatedByAPIKeyID != key.ID {
		return "", notFound
	}
	// A task read through the broker view (a broker workflow, or any task
	// read by a broker-project or agent-admin key) takes typed inputs only
	// and asks no question a client answers (broker design §5.2).
	if s.brokerViewFor(key, task) {
		return "", errors.New("BROKER_TASK: a broker task takes typed inputs only; it has no question to answer here")
	}
	switch task.Status {
	case persistence.TaskStatusAwaitingInput:
	case persistence.TaskStatusAwaitingApproval:
		return "", errors.New("WAITING_FOR_APPROVAL: approve or reject it on the paired phone")
	default:
		return "", fmt.Errorf("NOT_WAITING: the task is %s; there is no question to answer", task.Status)
	}
	openID, question, err := s.replyOpenCheckpoint(ctx, task.ID, args.CheckpointID)
	if err != nil {
		return "", err
	}
	if s.replyBeforeWrite1114 != nil {
		s.replyBeforeWrite1114()
	}
	meta, _ := json.Marshal(map[string]any{"via": "companion", "client_kind": key.ClientKind})
	answerID, err := taskanswer.Record(ctx, s.taskMessageRepo, taskanswer.Input{
		TaskID: task.ID, CheckpointID: openID, Content: args.Text, Metadata: meta, Principal: RequestPrincipal(ctx)})
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Str("key_id", key.ID).Msg("companion reply: write failed")
		if errors.Is(err, taskanswer.ErrResolve) {
			return "", errors.New("the answer was recorded but the question could not be closed")
		}
		return "", errors.New("the answer could not be written")
	}
	// The abort option of a recovery question ends the task (GitHub #1409).
	_, aborts := taskanswer.Aborts(question, "", args.Text)
	status := persistence.TaskStatusQueued
	var ok bool
	if aborts {
		status = persistence.TaskStatusCancelled
		var out taskcancel.Outcome
		out, err = taskanswer.Abort(ctx, s.taskRepo, s.taskMessageRepo, s.cancelTeardown(), task.ID, question, "", answerID)
		ok = out.Transitioned
		if out.TeardownErr != nil {
			s.logger.Error().Err(out.TeardownErr).Str("task_id", task.ID).Msg("companion reply: abort: container did not stop — it may still be running")
		}
	} else {
		ok, err = taskanswer.Resume(ctx, s.taskRepo, task.ID)
	}
	if err != nil {
		s.logger.Error().Err(err).Str("task_id", task.ID).Str("key_id", key.ID).Bool("aborts", aborts).Msg("companion reply: the task was not moved")
		if aborts {
			return "", errors.New("the answer was recorded but the task could not be stopped")
		}
		return "", errors.New("the answer was recorded but the task could not be resumed")
	}
	if !ok {
		// A lost race: the answer row stays written and is not rolled back,
		// as on the REST and console answer paths (push design, "Races").
		// Logged so the orphaned row can be found.
		s.logger.Warn().Str("task_id", task.ID).Str("key_id", key.ID).Str("checkpoint_id", openID).
			Msg("companion reply: lost the race; the answer row stays, the task was not resumed")
		if fresh, gerr := s.taskRepo.Get(ctx, task.ID); gerr == nil && fresh != nil {
			return "", fmt.Errorf("NOT_WAITING: the task is %s; there is no question to answer", fresh.Status)
		}
		return "", errors.New("NOT_WAITING: the task's current status could not be read")
	}
	if !aborts && s.rescheduler != nil {
		s.rescheduler.Wake()
	}
	s.logger.Info().Str("task_id", task.ID).Str("key_id", key.ID).Str("checkpoint_id", openID).Msg("companion reply")
	var cpOut any
	if openID != "" {
		cpOut = openID
	}
	b, _ := json.MarshalIndent(map[string]any{"task_id": task.ID, "answered": true, "checkpoint_id": cpOut, "status": status}, "", "  ")
	return string(b), nil
}

// companionOpenQuestion is status's open_question (change 3): the open
// checkpoint's Content, what the agent asked, cut to 2,000 bytes.
func (s *Server) companionOpenQuestion(ctx context.Context, task *persistence.Task) map[string]any {
	if s.taskMessageRepo == nil || task.Status != persistence.TaskStatusAwaitingInput || task.OpenCheckpointID == nil {
		return nil
	}
	// OpenCheckpointID is the denormalised pointer the checkpoint insert
	// sets and the resolve clears; it gates the read, and the read decides.
	cp, err := s.taskMessageRepo.GetOpenCheckpoint(ctx, task.ID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		s.logger.Warn().Err(err).Str("task_id", task.ID).Msg("companion status: the open question could not be read")
	}
	if err != nil || cp == nil {
		return nil
	}
	return map[string]any{"checkpoint_id": cp.ID, "text": auditredact.CutBeforeScan(cp.Content, 2000)}
}
