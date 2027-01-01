package missions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
)

// turn is one running turn of a mission.
type turn struct {
	s *Service
	m *persistence.Mission
	// seq is the number of the last stored message. Only the turn that holds
	// the fence writes messages, so it can count along.
	seq int64
	// creates counts the create_task calls of the current answer; with seq of
	// that answer it names a creation (taskKey).
	answerSeq int64
	creates   int
	// calls are those of the current answer still without a result. Results
	// come in the order of the calls; an id may be empty.
	calls []chat.ToolCall
	// late are the results of mission_wait and mission_ask. They are stored
	// by the end of the turn, in one transaction with what they decide.
	late      []persistence.MissionMessage
	isLate    bool
	wakeAt    *time.Time
	askedBack time.Time // the long wait that this turn asked back
	question  string
	overLimit bool // a question of this turn was one too many for the day
	unstored  bool // a message of this turn could not be written
	// active: something happened, so the turn is not an idle one.
	active bool
}

func (t *turn) message(kind, content string) persistence.MissionMessage {
	return persistence.MissionMessage{Kind: kind, Content: t.s.clean(content), CreatedAt: t.s.Now()}
}

func (t *turn) append(ctx context.Context, msgs []persistence.MissionMessage, consumed ...int64) error {
	if len(msgs) == 0 {
		return nil
	}
	if err := t.s.Missions.Append(ctx, t.m.ID, t.m.TurnNo, msgs, consumed); err != nil {
		return err
	}
	t.seq += int64(len(msgs))
	return nil
}

// runTurn runs a claimed turn to its end. It holds the lease while it runs
// and gives it back at once when the daemon shuts down.
func (s *Service) runTurn(ctx context.Context, cancel context.CancelFunc, m *persistence.Mission) {
	log := s.Log.With().Str("mission_id", m.ID).Int64("turn", m.TurnNo).Logger()
	stopRenewing := s.renewLease(ctx, cancel, m)
	end, err := s.guardedTurn(ctx, m)
	stopRenewing()
	// The end is stored even when the turn's context just ended; the fence,
	// not the context, says whether it may be.
	endCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer done()
	switch {
	case errors.Is(err, persistence.ErrMissionFenced):
		log.Info().Msg("missions: the turn no longer holds the mission; it stores nothing more")
		return
	case err != nil && ctx.Err() != nil:
		// Shut down, or stopped (then this changes nothing): the next scan
		// continues from the stored messages.
		if rerr := s.Missions.RenewLease(endCtx, m.ID, m.TurnNo, s.Now()); rerr != nil && !errors.Is(rerr, persistence.ErrMissionFenced) {
			log.Warn().Err(rerr).Msg("missions: an interrupted turn could not give its lease back; the next turn waits for the lease to run out")
		}
		return
	case err != nil:
		log.Warn().Err(err).Int("failed_in_a_row", m.FailedTurns+1).Msg("missions: the turn failed")
		end = s.failedEnd(m, err)
	}
	if m.LimitNoticeDay != "" && end.Status == persistence.MissionActive && end.NotBefore == nil && end.Notice == "" {
		end.Notice = "The mission goes on. It had slept at a limit."
	}
	if err := s.Missions.EndTurn(endCtx, m.ID, m.TurnNo, *end); err != nil {
		log.Warn().Err(err).Msg("missions: the end of the turn was not stored; the next turn continues from its messages")
		return
	}
	log.Info().Str("status", string(end.Status)).Msg("missions: turn ended")
}

func (s *Service) renewLease(ctx context.Context, cancel context.CancelFunc, m *persistence.Mission) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(renewEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := s.Missions.RenewLease(ctx, m.ID, m.TurnNo, s.Now().Add(leaseFor)); errors.Is(err, persistence.ErrMissionFenced) {
					cancel()
					return
				}
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// guardedTurn turns a panic into a failed turn: an unattended loop must not
// take the daemon down, again and again.
func (s *Service) guardedTurn(ctx context.Context, m *persistence.Mission) (end *persistence.MissionTurnEnd, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.Log.Error().Interface("panic", p).Bytes("stack", debug.Stack()).Str("mission_id", m.ID).Msg("missions: a turn panicked")
			end, err = nil, errors.New("internal error in the turn")
		}
	}()
	return s.turn(ctx, m)
}

func (s *Service) turn(ctx context.Context, m *persistence.Mission) (*persistence.MissionTurnEnd, error) {
	t := &turn{s: s, m: m}
	// A stop or a pause between the claim and the start of this turn found no
	// turn to cancel. Ask once more before a model call is paid.
	if err := s.Missions.RenewLease(ctx, m.ID, m.TurnNo, s.Now().Add(leaseFor)); err != nil {
		return nil, err
	}
	history, err := s.Missions.Messages(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	if n := len(history); n > 0 {
		t.seq = history[n-1].Seq
	}
	ended, err := t.recover(ctx, history)
	if err != nil {
		return nil, err
	}
	if ended {
		return t.end(ctx)
	}
	project := s.Project(m.ProjectID)
	if project == nil || project.IsArchived() {
		// Take the events first: an operator's message left in the inbox would
		// wake the mission at every scan, with a new notice each time.
		if err := t.takeEvents(ctx); err != nil {
			return nil, err
		}
		return parked(fmt.Sprintf("Project %s is no longer active, so this mission does nothing. Stop it, or answer after the project is back.", m.ProjectID)), nil
	}
	if end, err := t.checkLimits(ctx, project); end != nil || err != nil {
		return end, err
	}
	if err := t.takeEvents(ctx); err != nil {
		return nil, err
	}
	if history, err = s.Missions.Messages(ctx, m.ID); err != nil {
		return nil, err
	}
	state, err := t.stateBlock(ctx)
	if err != nil {
		return nil, err
	}
	system := systemPrompt(m.Charter, s.listsIssues(project), s.worksOnDrafts(project))
	window := s.Window(m.Model)
	msgs, used := t.context(system, history, state)
	compacted := used*10 > window*6
	if compacted {
		if msgs, used, err = t.shorten(ctx, system, history, state); err != nil {
			return t.summaryEnd(err)
		}
		if used*10 > window*6 {
			return parked(tooLong(used, window)), nil
		}
	}
	run := func(msgs []chat.Message) dispatcher.Result {
		return s.Turn(ctx, dispatcher.Request{
			Project: m.ProjectID, AllowedProjects: []string{m.ProjectID}, LeadSystemPrompt: system, Messages: msgs,
			Unattended: &dispatcher.UnattendedTurn{
				Allow: t.allow, Hold: t.hold, Tools: t.ownTools(project), RunTool: t.runTool, Store: t.store,
				Done:     func() bool { return t.wakeAt != nil || t.question != "" },
				MaxCalls: maxModelCalls, Model: m.Model, SessionID: m.ID,
			},
		})
	}
	res := run(msgs)
	if chat.IsContextOverflow(res.Err) && !compacted {
		// The turn may have stored messages before the refusal: read again.
		if history, err = s.Missions.Messages(ctx, m.ID); err != nil {
			return nil, err
		}
		if state, err = t.stateBlock(ctx); err != nil {
			return nil, err
		}
		covered := m.SummarySeq
		if msgs, _, err = t.shorten(ctx, system, history, state); err != nil {
			return t.summaryEnd(err)
		}
		if m.SummarySeq > covered { // else the same context would be refused again
			res = run(msgs)
		}
	}
	switch {
	case chat.IsContextOverflow(res.Err):
		return parked(tooLong(0, window)), nil
	case res.Err != nil && !dispatcher.IsTurnLimit(res.Err):
		if !t.unstored && (chat.IsUpstreamInfraError(res.Err) || chat.IsModelUnhealthy(res.Err)) {
			return nil, modelSilent{res.Err}
		}
		return nil, res.Err
	}
	return t.end(ctx)
}

// lastError opens the error in a notice. It can hold the address of a model's
// host, so only the mission's page and its command show it.
const lastError = "Last error: "

// WithoutError is a notice for a place that others may read.
func WithoutError(notice string) string {
	text, _, _ := strings.Cut(notice, moreMark+lastError)
	return text
}

// parked waits for the operator with a reason. The counters start again.
func parked(why string) *persistence.MissionTurnEnd {
	return &persistence.MissionTurnEnd{Status: persistence.MissionWaitingOperator, Notice: why}
}

func tooLong(used, window int) string {
	size := "The model refused this mission's conversation as too long"
	if used > 0 {
		size = fmt.Sprintf("This mission's conversation has reached about %d tokens, over 60%% of the model's window of %d", used, window)
	}
	return size + ", and making it shorter did not help. The mission does nothing more. Stop it and start a new one, with what it should carry over in the charter."
}

// modelSilent is a turn that failed because its model gave no answer. Any
// other failure, such as the daemon's own database, is not the model's.
type modelSilent struct{ error }

func (e modelSilent) Unwrap() error { return e.error }

// failedEnd retries a failed turn later, each time after a longer pause, and
// asks the operator after maxFailedTurns in a row. It never moves the mission
// to another model. Until then the notice says why the turn failed; it stands
// on the mission's page and is not sent (GitHub #1421).
func (s *Service) failedEnd(m *persistence.Mission, cause error) *persistence.MissionTurnEnd {
	failed := m.FailedTurns + 1
	if failed >= maxFailedTurns {
		model := m.Model
		if model == "" {
			model = "the chat model"
		}
		return parked(s.clean(fmt.Sprintf("%d turns in a row failed on %s, and no other model was used instead. Answer anything to make the mission try again."+moreMark+lastError+"%.500s", failed, model, s.clean(cause.Error()))))
	}
	retry := s.Now().Add(minSelfWake)
	if failed > 1 {
		retry = s.Now().Add(6 * minSelfWake)
	}
	why := persistence.MissionStepFailed
	if errors.As(cause, new(modelSilent)) {
		why = persistence.MissionModelSilent
	}
	return &persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &retry, NotBefore: &retry,
		IdleTurns: m.IdleTurns, FailedTurns: failed, Notice: s.clean(fmt.Sprintf(why+moreMark+lastError+"%.500s", s.clean(cause.Error())))}
}

// store writes a message of the turn before the turn goes on, and returns it
// as stored: cleaned of secrets, and with calls every provider accepts. The
// model reads that one, in this turn as in the later ones.
func (t *turn) store(ctx context.Context, m chat.Message) (chat.Message, error) {
	msg := t.message(persistence.MissionMessageAssistant, m.Content)
	m.Content = msg.Content
	switch m.Role {
	case "tool":
		m.ToolCallID = persistence.CleanText(m.ToolCallID)
		msg.Kind, msg.ToolCallID = persistence.MissionMessageTool, m.ToolCallID
		if len(t.calls) > 0 {
			msg.Sources = t.toolSources(ctx, t.calls[0], msg.Content)
			t.calls = t.calls[1:]
		} else {
			msg.Sources = []persistence.MissionSource{unknownSource("(call "+m.ToolCallID+")", "a result without a call")}
		}
		if t.isLate {
			t.isLate = false
			t.late = append(t.late, msg)
			return m, nil
		}
	case "user": // the chat loop's own remark to the model
		msg.Kind = persistence.MissionMessageEvent
	case "assistant":
		t.calls = m.ToolCalls
		if len(m.ToolCalls) > 0 {
			// Each call's arguments are cleaned by themselves, so the list
			// stays readable whatever was cut out.
			calls := slices.Clone(m.ToolCalls)
			for i := range calls {
				calls[i].ID = persistence.CleanText(calls[i].ID)
				calls[i].Function.Name = t.s.clean(calls[i].Function.Name)
				calls[i].Function.Arguments = t.s.clean(calls[i].Function.Arguments)
			}
			raw, err := json.Marshal(calls)
			if err != nil {
				return m, err
			}
			msg.ToolCalls = string(raw)
			m.ToolCalls = chat.ReplayableToolCalls(calls)
		}
	}
	if err := t.append(ctx, []persistence.MissionMessage{msg}); err != nil {
		t.unstored = true
		return m, err
	}
	if m.Role == "assistant" {
		t.answerSeq, t.creates = t.seq, 0
	}
	return m, nil
}

// recover completes an interrupted answer: every tool call without a result
// gets one, so the conversation can go on and nothing is repeated blindly.
// ended is true when that answer had already ended the turn.
func (t *turn) recover(ctx context.Context, history []persistence.MissionMessage) (ended bool, err error) {
	last := -1
	for i, m := range history {
		if m.Kind == persistence.MissionMessageAssistant {
			last = i
		}
	}
	if last < 0 || history[last].ToolCalls == "" {
		return false, nil
	}
	var calls []chat.ToolCall
	if err := json.Unmarshal([]byte(history[last].ToolCalls), &calls); err != nil {
		return false, fmt.Errorf("stored tool calls of message %d: %w", history[last].Seq, err)
	}
	stored := 0
	for _, m := range history[last+1:] {
		if m.Kind == persistence.MissionMessageTool {
			stored++
		}
	}
	if stored >= len(calls) {
		return false, nil
	}
	// Results are stored in the order of the calls, except those of a wait or
	// a question, which only the end of a turn stores. So the place of a call
	// says whether its result is there; an id does not, some providers leave
	// it empty.
	t.answerSeq = history[last].Seq
	var missing []persistence.MissionMessage
	for _, c := range calls {
		if c.Function.Name == toolCreateTask {
			t.creates++
		}
		content := "interrupted; it may or may not have happened, check before you repeat it"
		if c.Function.Name == toolWait || c.Function.Name == toolAsk {
			content = t.runTool(ctx, c) // no effect but on the end of this turn
		}
		if !t.isLate && stored > 0 {
			stored--
			continue
		}
		switch c.Function.Name {
		case toolCreateTask:
			if content, err = t.recoverCreate(ctx); err != nil {
				return false, err
			}
		case ToolReport:
			content = t.runTool(ctx, c) // it stores the same report once
		}
		msg := t.message(persistence.MissionMessageTool, content)
		msg.ToolCallID = c.ID
		if t.isLate {
			t.isLate = false
			t.late = append(t.late, msg)
			continue
		}
		missing = append(missing, msg)
	}
	if err := t.append(ctx, missing); err != nil {
		return false, err
	}
	return t.wakeAt != nil || t.question != "", nil
}

// end decides what the mission waits for and what the turn's end stores.
func (t *turn) end(ctx context.Context) (*persistence.MissionTurnEnd, error) {
	end := &persistence.MissionTurnEnd{Messages: t.late, Status: persistence.MissionActive}
	if t.question != "" {
		if words := t.steered(ctx); words != "" {
			now := t.s.Now()
			end.NextWakeAt = &now
			end.Messages = append(end.Messages, t.message(persistence.MissionMessageJudge,
				foundPrefix+". The operator wrote this earlier, before your question:\n"+words))
			t.s.Log.Info().Str("mission_id", t.m.ID).Msg("missions: a question was answered from what the operator wrote earlier")
			return end, nil
		}
		notice, err := t.questionNotice(ctx)
		if err != nil {
			return nil, err
		}
		end.Status, end.Notice = persistence.MissionWaitingOperator, notice
		return end, nil
	}
	if t.wakeAt != nil {
		end.NextWakeAt = t.wakeAt
		return end, nil
	}
	if !t.active {
		end.IdleTurns = t.m.IdleTurns + 1
		if end.IdleTurns >= maxIdleTurns {
			return parked(fmt.Sprintf("%d turns in a row brought nothing: no task started or ended. What should this mission do next, or should it stop?", maxIdleTurns)), nil
		}
	}
	open, err := t.s.openTasks(ctx, t.m.ID)
	if err != nil {
		return nil, err
	}
	for _, task := range open {
		if own, err := t.s.reports(ctx, task); err != nil {
			return nil, err
		} else if own {
			return end, nil // the task's event wakes the mission
		}
	}
	wake := t.s.Now().Add(idleWake)
	end.NextWakeAt = &wake
	return end, nil
}

// foundPrefix opens a message of the kind judge.
const foundPrefix = "Found by the project's judge, not a new message"

// steered is the operator's earlier words that answer the turn's question, ""
// when the operator has to be asked.
func (t *turn) steered(ctx context.Context) string {
	if t.s.Steer == nil {
		return ""
	}
	msgs, err := t.s.Missions.Messages(ctx, t.m.ID)
	if err != nil {
		t.s.Log.Warn().Err(err).Str("mission_id", t.m.ID).Msg("missions: the operator's messages could not be read; the question goes to the operator")
		return ""
	}
	inRow := 0
	for _, m := range msgs {
		switch m.Kind {
		case persistence.MissionMessageOperator:
			inRow = 0
		case persistence.MissionMessageJudge:
			inRow++
		}
	}
	if inRow >= maxSteered {
		return ""
	}
	words, err := t.s.Steer(ctx, t.m, msgs, t.s.clean(t.question))
	if err != nil {
		t.s.Log.Info().Err(err).Str("mission_id", t.m.ID).Msg("missions: the judge leaves the question to the operator")
		return ""
	}
	return words
}

// reports says whether the end of a task wakes the mission: its own tasks do,
// and continuations in a line from one of them. A task further down, or a
// continuation of it, reports to its parent (RecordMissionTaskEvent).
func (s *Service) reports(ctx context.Context, task *persistence.Task) (bool, error) {
	for task.ParentTaskID != nil {
		if task.CreationSource != persistence.TaskCreationSourceCheckpoint {
			return false, nil
		}
		parent, err := s.Tasks.Get(ctx, *task.ParentTaskID)
		if errors.Is(err, persistence.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		task = parent
	}
	return true, nil
}
