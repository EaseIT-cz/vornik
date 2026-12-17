package conversation

// SessionChannelResolver is a channel resolver that can pick the channel
// instance owning one session (GitHub #1119): with two Slack apps on one
// team, "the slack channel" is not one channel, and a push sent through the
// wrong app fails or is posted by the wrong bot.
type SessionChannelResolver interface {
	ResolveChannelForSession(name, sessionID string) Channel
}

// NamedChannelResolver is the by-name lookup every resolver offers.
type NamedChannelResolver interface {
	ResolveChannel(name string) Channel
}

// ResolveForSession returns the channel to send to sessionID through: the
// session's owner when r can tell, else the channel registered under name.
func ResolveForSession(r NamedChannelResolver, name, sessionID string) Channel {
	if sr, ok := r.(SessionChannelResolver); ok {
		return sr.ResolveChannelForSession(name, sessionID)
	}
	return r.ResolveChannel(name)
}
