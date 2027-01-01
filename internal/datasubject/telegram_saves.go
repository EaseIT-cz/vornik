package datasubject

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/atomicfile"
)

// Telegram's named saves (slice 5d-2, design §15.18.1). "/save <name>" writes
// a chat's active lane to <dir of session_path>/saves/<chat_id>/<name>.json,
// outside channel_sessions and outside the fence. The erasure reaches them
// from vornikctl, which reads the same config, and treats them as the chat
// itself: they are deleted with it (§15.19), or masked where the chat is another
// person's alone (§15.23).
//
// see LLD § https://docs.vornik.io §15.18.1, §15.23

// TelegramSaves locates the named saves. Root is the directory holding
// telegram.session_path; empty means the bot keeps no files.
type TelegramSaves struct {
	Root string
}

// eraseTelegramSaves deletes or masks the chat's named saves. Called for every
// telegram session action that got past the fence and identifier checks,
// whatever happened to the row itself.
func (e *Executor) eraseTelegramSaves(a Action, chatID string, ids []string, res *ErasureResult) {
	if e.TelegramSaves == nil || e.TelegramSaves.Root == "" {
		return
	}
	if _, err := strconv.ParseInt(chatID, 10, 64); err != nil {
		return // not a chat id: no save directory can exist for it
	}
	root := e.TelegramSaves.Root
	if _, err := os.Stat(root); err != nil {
		e.deferRedaction(a, res, fmt.Sprintf("the Telegram saves directory %s is not reachable from this "+
			"host (%v); run the erasure where the daemon runs", filepath.Join(root, "saves", chatID), err))
		return
	}
	dir := filepath.Join(root, "saves", chatID)
	names, err := e.TelegramSaves.list(chatID)
	if err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID,
			Err: fmt.Sprintf("list the Telegram saves in %s: %v", dir, err)})
		return
	}
	for _, name := range names {
		if a.Disposition == DispositionRedact && a.masksSession("telegram") {
			e.maskTelegramSave(a, filepath.Join(dir, name), ids, res)
		} else {
			e.eraseTelegramSave(a, filepath.Join(dir, name), res)
		}
	}
}

// list returns the file names of the chat's saves, sorted.
func (s *TelegramSaves) list(chatID string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "saves", chatID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, en := range entries {
		if !en.IsDir() && strings.HasSuffix(en.Name(), ".json") {
			names = append(names, en.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// Notes says, for a report or a preview, which of the Telegram chats among these
// channel_sessions row ids have saved copies, or that this could not be read. The copies are files, so no search
// of the database finds them (GitHub #1494).
func (s *TelegramSaves) Notes(chatRowIDs []string) []string {
	if s == nil || s.Root == "" {
		return nil
	}
	var notes []string
	for _, row := range chatRowIDs {
		kind, chatID, err := ParseChannelSessionRowID(row)
		if err != nil {
			chatID = row // a link from before the row id named the channel
		} else if kind != "telegram" {
			continue
		}
		if _, err := strconv.ParseInt(chatID, 10, 64); err != nil {
			continue
		}
		names, err := s.list(chatID)
		if err == nil && len(names) == 0 {
			_, err = os.Stat(s.Root)
		}
		switch {
		case err != nil:
			notes = append(notes, fmt.Sprintf("Whether the Telegram chat %s has copies saved with /save could not be read on this host.", chatID))
		case len(names) > 0:
			notes = append(notes, fmt.Sprintf("The Telegram chat %s has %d copies saved with /save. They are files (saves/%s beside the "+
				"bot's session file) and are not shown here. An erasure treats them as it treats the chat.", chatID, len(names), chatID))
		}
	}
	return notes
}

func saveRowID(a Action, path string) string {
	return a.RowID + " (saved copy " + strings.TrimSuffix(filepath.Base(path), ".json") + ")"
}

// maskTelegramSave masks the subject in one saved copy of a chat that is
// another person's. A copy that cannot be masked is deferred and stays as it is.
func (e *Executor) maskTelegramSave(a Action, path string, ids []string, res *ErasureResult) {
	a.RowID = saveRowID(a, path)
	raw, err := os.ReadFile(path) // #nosec G304 -- a file of the saves directory listed above
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: fmt.Sprintf("read %s: %v", path, err)})
		return
	}
	before := string(raw)
	after, err := maskJSON(before, ids)
	if err == nil {
		err = verifyJSONStrings(after, ids)
	}
	if err != nil {
		e.deferRedaction(a, res, reasonSessionMasking)
		return
	}
	if after == before || !e.reviewApproved(a, before, after, ids, TranscriptMaskModel, res) {
		return
	}
	if err := atomicfile.Write(path, []byte(after)); err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: fmt.Sprintf("write %s: %v", path, err)})
		return
	}
	res.Redacted = append(res.Redacted, RedactedAction{
		Table: a.Table, RowID: a.RowID, BeforeHash: hashFields(map[string]*string{"history": &before}),
		AfterHash: hashFields(map[string]*string{"history": &after}), Model: TranscriptMaskModel, Kind: a.sessionRedactionKind("telegram", 0),
		Verified: true, ReviewBypassed: e.Redact.ApplyWithoutReview,
	})
}

func (e *Executor) eraseTelegramSave(a Action, path string, res *ErasureResult) {
	rowID := saveRowID(a, path)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: rowID,
			Err: fmt.Sprintf("remove %s: %v", path, err)})
		return
	}
	res.Deleted = append(res.Deleted, DeletedRecord{Table: a.Table, RowID: rowID})
}

// telegramChatID returns the chat id of a telegram session action, from the
// row id or, for a legacy bare id, from the loaded row.
func telegramChatID(ctx context.Context, store ChannelSessionStore, rowID string) (string, bool) {
	if kind, sid, err := ParseChannelSessionRowID(rowID); err == nil {
		return sid, kind == "telegram"
	}
	s, found, err := store.LoadSession(ctx, rowID)
	if err != nil || !found {
		return "", false
	}
	return s.SessionID, s.Kind == "telegram"
}
