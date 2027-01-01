package missions

import (
	"context"

	"vornik.io/vornik/internal/persistence"
)

// What internal/missiontalk needs of a mission beyond the operator's actions
// (GitHub #1378; design 10.30).

func (s *Service) sayFromChat(ctx context.Context, id, text string, from persistence.MissionChatReply) (bool, error) {
	text, err := s.operatorWords(text)
	if err != nil {
		return false, err
	}
	from.MissionID, from.CreatedAt = id, s.Now()
	return s.Missions.AddChatMessage(ctx, text, from)
}

// AnswerWarning opens an answer that may repeat text from outside.
const AnswerWarning = "This answer may repeat text from an outside source."

// ForChat makes a mission's text safe to show in a chat: when the mission has
// read outside text, no address, mention or command in it is live. outside
// says that this was done.
func (s *Service) ForChat(ctx context.Context, id, text string) (safe string, outside bool, err error) {
	if outside, err = s.readOutside(ctx, id); err != nil || !outside {
		return text, outside, err
	}
	return plainText(text), true, nil
}

// PlainText rewrites what a chat makes live by itself.
func PlainText(s string) string { return plainText(s) }
