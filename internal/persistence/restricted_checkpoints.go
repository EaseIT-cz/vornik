package persistence

import (
	"context"
	"database/sql"
)

// RestrictedCheckpointText replaces a checkpoint question a channel must not
// forward (GitHub #994).
const RestrictedCheckpointText = "This checkpoint is restricted under Art 18; answer it in the console."

// restrictedCheckpointMeta names a kind that no chat may answer. Without a kind a
// withheld budget question looked like a plain one, and a chat could answer it.
const restrictedCheckpointMeta = `{"kind":"restricted"}`

// RestrictedCheckpoints wraps the task-message repository that channels read
// open checkpoints from (Telegram, Slack, the steering notifier). A checkpoint linked
// to a subject under an active Art 18 restriction comes back with its
// question replaced by RestrictedCheckpointText and no options (labels can
// carry the same personal data), so nothing of it leaves the host, and with a
// kind that steering refuses to answer from a chat; a failed check does the same (GitHub #994, GDPR design §4.27.5 item 8). Every other
// method passes through, and the console and the API keep the plain
// repository: the operator reads the checkpoint there, marked.
type RestrictedCheckpoints struct {
	TaskMessageRepository
	screen *SQLRestrictionScreen
}

// NewRestrictedCheckpoints wraps inner, checking restrictions in db; a nil db
// makes every check fail, which withholds.
func NewRestrictedCheckpoints(inner TaskMessageRepository, db *sql.DB) *RestrictedCheckpoints {
	r := &RestrictedCheckpoints{TaskMessageRepository: inner, screen: &SQLRestrictionScreen{}}
	if db != nil {
		r.screen = NewSQLRestrictionScreen(db)
	}
	return r
}

// GetOpenCheckpoint implements TaskMessageRepository.
func (r *RestrictedCheckpoints) GetOpenCheckpoint(ctx context.Context, taskID string) (*TaskMessage, error) {
	cp, err := r.TaskMessageRepository.GetOpenCheckpoint(ctx, taskID)
	if err != nil || cp == nil {
		return cp, err
	}
	got, cerr := r.screen.RestrictedLinkedRows(ctx, TextTableTaskMessages, []string{cp.ID})
	if cerr == nil && !got[cp.ID] {
		return cp, nil
	}
	withheld := *cp
	withheld.Content = RestrictedCheckpointText
	withheld.Metadata = []byte(restrictedCheckpointMeta)
	return &withheld, nil
}
