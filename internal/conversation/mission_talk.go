package conversation

import "context"

// Talking to a mission from a chat (GitHub #1378; missions design 10.30). One
// mechanism, internal/missiontalk, serves every channel; it is named here
// because the dispatcher and the channels cannot import it.

// MissionSpeaker is the person behind a message, as the channel knows them.
type MissionSpeaker struct {
	// Private: nobody else reads this chat.
	Private bool
	// Account is the administrator's account ("user:<id>") the speaker is
	// linked to, "" when the speaker may not steer missions here.
	Account string
	// Projects are those the speaker may reach in this chat; "*" is every
	// project, an empty list none.
	Projects []string
}

// MissionChannel is implemented by a channel that knows who is an
// administrator and which words a person typed themselves. No mission can be
// steered through a channel without it.
type MissionChannel interface {
	Channel
	MissionSteerer(ctx context.Context, msg ChannelMessage) MissionSpeaker
}

// MissionTalk routes a person's words to a mission.
type MissionTalk interface {
	// Take reports whether the message was for a mission, or refused as one.
	// It has then been answered, and the project's assistant must not see it.
	Take(ctx context.Context, ch Channel, msg ChannelMessage) bool
	// Offer asks a person who just switched to a project with a live mission
	// whom they want to talk to. It says nothing in every other case.
	Offer(ctx context.Context, ch Channel, msg ChannelMessage, projectID string)
	// Press does what a button of a mission's message says. msg names the chat,
	// the person and, as ID, the message with the button. A refusal is
	// returned, for the person alone; everything else is said in the chat.
	Press(ctx context.Context, ch Channel, msg ChannelMessage, data string) (refusal string)
	// Leave takes the chat off its mission.
	Leave(ctx context.Context, ch Channel, sessionID string) error
}

// MissionButton opens the callback data of every button of a mission.
const MissionButton = "mission:"
