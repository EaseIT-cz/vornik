package missions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"vornik.io/vornik/internal/persistence"
)

// The operator's actions, one path for REST and the console (GitHub #1295;
// design 10.18). Who may act is the caller's question; the rest is here.

// The kinds of Action.
const (
	ActionSay     = "say"
	ActionPause   = "pause"
	ActionResume  = "resume"
	ActionStop    = "stop"
	ActionEdit    = "edit"
	ActionUntaint = "untaint"
)

var (
	// ErrNoSuchAction names an action that does not exist.
	ErrNoSuchAction = errors.New("no such mission action")
	// ErrQuestionChanged refuses an answer to a question the mission no longer
	// asks. Nothing was sent.
	ErrQuestionChanged = errors.New("the mission asks something else now")
)

// Action is one thing an operator does to a mission.
type Action struct {
	Kind string
	// Text is what Say sends. Question, when set, is the QuestionMark of the
	// question it answers.
	Text, Question string
	// Chat, when set, is the chat Say comes from; the answer goes back there.
	// Outcome.Changed is then false for a message that was delivered twice.
	Chat *persistence.MissionChatReply
	Edit persistence.MissionEdit
	// By says who acts, for the admin audit of an edit and a cleared source
	// list: Principal, Source, IP and UserAgent.
	By persistence.AdminAuditEntry
}

// Outcome is the mission after an action.
type Outcome struct {
	Mission *persistence.Mission
	Changed bool
	// Note is what the operator must know about an action that was done.
	Note string
}

const stopNote = "The mission is stopped. Some of its tasks could not be cancelled yet; the daemon tries again every 10 seconds."

// Act does one action to a mission of the project; persistence.ErrNotFound when
// the project has no such mission.
func (s *Service) Act(ctx context.Context, projectID, id string, a Action) (Outcome, error) {
	m, err := s.ofProject(ctx, projectID, id)
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{}
	audit := func() *persistence.AdminAuditEntry {
		e := a.By
		e.ID, e.Action, e.Target = persistence.GenerateID("admaud"), "mission."+a.Kind, id
		return &e
	}
	switch a.Kind {
	case ActionSay:
		if a.Question != "" && m.Status == persistence.MissionWaitingOperator && a.Question != QuestionMark(m) {
			return Outcome{}, ErrQuestionChanged
		}
		if a.Chat != nil {
			out.Changed, err = s.sayFromChat(ctx, id, a.Text, *a.Chat)
		} else {
			out.Changed, err = true, s.Say(ctx, id, a.Text)
		}
	case ActionPause:
		out.Changed, err = s.Pause(ctx, id)
	case ActionResume:
		out.Changed, err = s.Resume(ctx, id)
	case ActionStop:
		out.Changed, err = s.Stop(ctx, id)
		if out.Changed && err != nil {
			s.Log.Error().Err(err).Str("mission_id", id).Msg("mission stopped, but not every task was cancelled")
			err, out.Note = nil, stopNote
		}
	case ActionEdit:
		out.Changed, err = true, s.Edit(ctx, id, a.Edit, audit())
	case ActionUntaint:
		var cleared []persistence.MissionSource
		cleared, err = s.Untaint(ctx, id, audit())
		out.Changed = len(cleared) > 0
	default:
		err = ErrNoSuchAction
	}
	if err != nil {
		return Outcome{}, err
	}
	if out.Mission, err = s.Missions.Get(ctx, id); err == nil && a.Kind == ActionSay {
		out.Note = SaidNote(out.Mission, s.Now())
	}
	return out, err
}

func (s *Service) ofProject(ctx context.Context, projectID, id string) (*persistence.Mission, error) {
	m, err := s.Missions.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.ProjectID != projectID {
		return nil, persistence.ErrNotFound
	}
	return m, nil
}

// OutsideWarning opens a question that may repeat text from outside.
const OutsideWarning = "This question may repeat text from an outside source."

// QuestionMark names the text the mission last told the operator, so an answer
// can say what it answers.
func QuestionMark(m *persistence.Mission) string {
	sum := sha256.Sum256([]byte(m.Notice))
	return hex.EncodeToString(sum[:])
}

// maxStoppedShown bounds the ended missions of an overview.
const maxStoppedShown = 50

// Summary is one row of the overview.
type Summary struct {
	Mission *persistence.Mission
	// Answered: the operator wrote and the mission has not read it yet.
	Answered    bool
	OpenTasks   int
	TokensToday int64
	Usage       []persistence.MissionUsage
}

// Overview returns the missions of every project, newest first: all that live
// and the newest that were stopped. more counts the stopped ones left out.
func (s *Service) Overview(ctx context.Context) (rows []Summary, more int, err error) {
	all, err := s.Missions.ListAll(ctx)
	if err != nil {
		return nil, 0, err
	}
	stopped := 0
	for _, m := range all {
		row := Summary{Mission: m}
		if m.Status == persistence.MissionStopped {
			if stopped++; stopped > maxStoppedShown {
				more++
				continue
			}
		} else {
			if row.Answered, err = s.answered(ctx, m); err != nil {
				return nil, 0, err
			}
			open, err := s.openTasks(ctx, m.ID)
			if err != nil {
				return nil, 0, err
			}
			row.OpenTasks = len(open)
			if row.TokensToday, err = s.Missions.TokensToday(ctx, m.ID, s.Now()); err != nil {
				return nil, 0, err
			}
		}
		if row.Usage, err = s.Missions.Usage(ctx, m.ID); err != nil {
			return nil, 0, err
		}
		rows = append(rows, row)
	}
	return rows, more, nil
}

// Waiting returns the missions of every project that cannot go on without the
// operator, newest first.
func (s *Service) Waiting(ctx context.Context) ([]*persistence.Mission, error) {
	all, err := s.Missions.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	var out []*persistence.Mission
	for _, m := range all {
		if m.Status != persistence.MissionWaitingOperator {
			continue
		}
		answered, err := s.answered(ctx, m)
		if err != nil {
			return nil, err
		}
		if !answered {
			out = append(out, m)
		}
	}
	return out, nil
}

// Usage is what the mission cost since it started, by task.
func (s *Service) Usage(ctx context.Context, id string) ([]persistence.MissionUsage, error) {
	return s.Missions.Usage(ctx, id)
}

func (s *Service) answered(ctx context.Context, m *persistence.Mission) (bool, error) {
	pending, err := s.Missions.PendingEvents(ctx, m.ID)
	return fromOperator(pending), err
}

func fromOperator(pending []persistence.MissionEvent) bool {
	for _, e := range pending {
		if e.Kind == persistence.MissionEventOperator {
			return true
		}
	}
	return false
}
