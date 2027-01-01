package email

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"strings"
)

// Which conversation a message belongs to (conversation-channel design, GitHub
// #1750). The thread headers are the sender's own text: a person who knows one
// message id can name any thread. So a thread that already has a conversation
// takes a new sender in only when a message in it was addressed to that person.

// maxThreadRefs is how many references are looked at. The conversation is the
// first one in almost every message.
const maxThreadRefs = 20

// SetThreadMembers gives the channel a durable record of the conversations that
// this process has not seen, as SetThreadLookup does for the recipient: known
// says that the thread has one, member that the address wrote in it. Call it at
// wiring.
func (c *Channel) SetThreadMembers(f func(ctx context.Context, sessionID, addr string) (known, member bool)) {
	c.threadMembers = f
}

// threadFor is the session of an accepted message: its thread when the sender
// may join it, else a conversation of the sender's own.
func (c *Channel) threadFor(ctx context.Context, parsed ParsedMessage, uid string) string {
	root := threadSessionID(parsed)
	if c.mayJoin(ctx, root, parsed.From) {
		return root
	}
	c.logger.Info().Str("uid", uid).Str("from_domain", senderDomain(parsed.From)).
		Msg("email: the sender has no part in the thread the message names; it starts a conversation of its own")
	// The sender's own conversation from an earlier message, when they still
	// answer in the old thread.
	for i, ref := range parsed.References {
		if i == maxThreadRefs {
			break
		}
		if _, member := c.threadMember(ctx, ref, parsed.From); member {
			return ref
		}
	}
	if c.mayJoin(ctx, parsed.MessageID, parsed.From) {
		return parsed.MessageID
	}
	// No message id, or one that names somebody else's conversation.
	sum := sha256.Sum256([]byte(parsed.From + "\n" + parsed.MessageID + "\n" + uid))
	return hex.EncodeToString(sum[:16]) + "@thread.invalid"
}

func (c *Channel) mayJoin(ctx context.Context, sessionID, addr string) bool {
	if sessionID == "" {
		return false
	}
	known, member := c.threadMember(ctx, sessionID, addr)
	return member || !known
}

func (c *Channel) threadMember(ctx context.Context, sessionID, addr string) (known, member bool) {
	c.sessionsMu.Lock()
	if e, ok := c.sessions[sessionID]; ok {
		known = true
		_, wrote := e.participants[addr]
		_, addressed := e.addressed[addr]
		member = wrote || addressed
	}
	c.sessionsMu.Unlock()
	if member || c.threadMembers == nil {
		return known, member
	}
	stored, member := c.threadMembers(ctx, sessionID, addr)
	return known || stored, member
}

// recipients are the addresses in To and Cc, in lower case. A header that
// cannot be read gives none.
func recipients(h mail.Header) []string {
	var out []string
	for _, name := range []string{"To", "Cc"} {
		list, err := h.AddressList(name)
		if err != nil {
			continue
		}
		for _, a := range list {
			out = append(out, strings.ToLower(a.Address))
		}
	}
	return out
}
