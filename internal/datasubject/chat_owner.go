package datasubject

import "fmt"

// Whose conversation a session is (GitHub #1398). A stored conversation does not
// say who wrote each message, except on e-mail, so the owner is read from what
// was recorded with it, never from the text. In a web chat only the subject's own
// has messages removed; in any other the subject is masked. A Telegram, Slack or
// GitHub conversation is deleted whole (§15.19), because the subject's own words
// cannot be told apart, except one that the records show to be another person's
// alone: it holds none of the subject's words, so masking is complete.
//
// see LLD § https://docs.vornik.io §15.21, §15.23

// ChatOwnership says who a conversation belongs to, seen from one subject. Set for
// a web chat, and for a Telegram or Slack chat that is another person's alone.
type ChatOwnership string

// What the records say about one conversation.
const (
	ChatOwnedBySubject ChatOwnership = "subject"
	ChatOwnedByOther   ChatOwnership = "someone_else"
	ChatOwnerUnknown   ChatOwnership = "not_recorded"
)

// ChatOwner is the owner of one conversation. AccountID and Name are the other
// person's: they are for the administrator and never reach the subject.
type ChatOwner struct {
	Kind      string // the session's kind, such as "webchat" or "telegram"
	Ownership ChatOwnership
	AccountID string
	Name      string
}

// ForOperator says whose conversation it is and what a confirmed link does.
func (o ChatOwner) ForOperator() string {
	what := "private chat"
	if ChannelSessionSingleSpeaker(o.Kind) {
		what = "web chat"
	}
	switch o.Ownership {
	case ChatOwnedBySubject:
		return "This person's own web chat: an erasure removes what they wrote in it."
	case ChatOwnedByOther:
		if o.AccountID == "" {
			return o.unexplainedPrivateChat()
		}
		return fmt.Sprintf("The %s of %s (account %s): an erasure masks this person in it and removes no message.", what, o.Name, o.AccountID)
	case ChatOwnerUnknown:
		return "Whose web chat this is was not recorded, so it counts as somebody else's: an erasure masks this " +
			"person in it and removes no message. If it is their own, record it first: vornikctl subject identify " +
			"--kind web_chat with the part of the row id after \"webchat/\"."
	}
	if o.Kind != "" && !ChannelSessionAttributed(o.Kind) {
		return "This conversation does not record who wrote what: an erasure deletes all of it, with what other " +
			"people wrote. Confirm it only if this person may have written in it."
	}
	return ""
}

// maskOnly: the chat is not known to be the subject's.
func (o ChatOwner) maskOnly() bool {
	return o.Ownership == ChatOwnedByOther || o.Ownership == ChatOwnerUnknown
}

// Kinds of redaction of such a conversation (RedactedAction.Kind).
const (
	ChatOfOther      = "chat_of_someone_else"
	ChatOwnerMissing = "chat_owner_not_recorded"
)

// The subject-facing sentences.
const (
	NarrativeChatOfOther = "By our records this is another person's own conversation with the assistant, and it mentioned you. " +
		"Your known identifiers were masked in it. Nothing that person wrote was removed, so the surrounding words " +
		"may still identify you. If it was yours, tell the operator."
	NarrativeChatOwnerMissing = "This is a conversation with the assistant in a browser, and we have no record of " +
		"whose it was, so we treated it as another person's: your known identifiers were masked in it and no message " +
		"was removed. If it was yours, tell the operator, who can then remove what you wrote."
)

// ownWebChat reports whether every user message of the session is the
// subject's.
func (a Action) ownWebChat(kind string) bool {
	return ChannelSessionSingleSpeaker(kind) && a.ChatOwnership == ChatOwnedBySubject
}

// unexplainedPrivateChat is the sentence for a private chat whose id no account
// has: we know that it is not the subject's recorded one, not whose it is.
func (o ChatOwner) unexplainedPrivateChat() string {
	who, id := "Telegram number", "telegram:<number>"
	if o.Kind == "slack" {
		who, id = "Slack user id", "slack:<user id>"
	}
	return "This private chat belongs to a " + who + " that no account has and that is not the one recorded for this person. " +
		"An erasure masks this person in it and removes no message. If it is theirs too, record it first: " +
		"vornikctl subject identify <subject-id> --kind channel --value " + id
}

// masksSession reports whether a redaction of the session masks it. Otherwise it
// deletes the session: the subject may have written in it, nothing says which
// messages are theirs, and there is no ground to keep those (#346 Q5, §15.19).
func (a Action) masksSession(kind string) bool {
	return ChannelSessionAttributed(kind) || a.ChatOwnership == ChatOwnedByOther
}

// sessionRedactionKind names what a masking did to a session.
func (a Action) sessionRedactionKind(kind string, own int) string {
	switch {
	case own > 0 || a.ownWebChat(kind):
		return SessionTombstoned
	case a.ChatOwnership == ChatOwnedByOther:
		return ChatOfOther
	case !ChannelSessionSingleSpeaker(kind):
		return TranscriptMasked
	}
	return ChatOwnerMissing
}
