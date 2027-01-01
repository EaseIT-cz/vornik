package conversation

// accessChecker is a channel that can say whether a person may read a
// project's results in a session at this moment. An empty projectID asks only
// whether the person may still use the channel.
type accessChecker interface {
	MayStillRead(sessionID, person, projectID string) bool
}

// MayStillRead is the question to ask before something is sent to a person who
// asked for it earlier: they may have lost access since (GitHub #1406, #1417).
// person is "<channel>:<speaker>". A channel that knows no such rule is not
// asked, and a session that several people read has no one person to ask about.
func MayStillRead(ch Channel, sessionID, person, projectID string) bool {
	c, ok := ch.(accessChecker)
	return !ok || c.MayStillRead(sessionID, person, projectID)
}
