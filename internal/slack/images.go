package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"vornik.io/vornik/internal/conversation"
)

// fileEngagement decides whether a shared image or recording should start a turn,
// and the thread root the reply should use (a recording does not use the root). It
// mirrors addressedToUs for the text path, which the image path historically
// skipped — so the bot described any image in an allow-listed channel, including
// one posted in an unrelated thread, and answered on the main channel because
// file_shared carries no thread_ts (operator report 2026-08-01).
//
//   - DM: always ours.
//   - channel/group image inside a thread: only if we are engaged in that
//     thread (we started it or were tagged into it → we hold history for it).
//   - channel/group image at top level: only if its own message tagged us.
//
// Returns (threadRoot, allowed): threadRoot is the real thread_ts for a thread,
// or ChannelSessionThreadRoot ("main") at channel level, so the reply lands
// where the human posted.
func (c *Channel) fileEngagement(ctx context.Context, p eventPayload, inst *installation, meta *slackFile) (string, bool) {
	ev := p.Event
	if isDirectMessageChannel(ev.ChannelType, ev.Channel) {
		return ChannelSessionThreadRoot, true
	}
	msgTs, threadTs, ok := meta.shareIn(ev.Channel)
	if !ok {
		// No recorded share for this channel — we cannot establish context, so
		// we drop rather than answer unconditionally (a missed image is
		// recoverable by tagging; an unsolicited one is not).
		return "", false
	}
	if threadTs != "" {
		// A thread is ours if we hold history for it (we were tagged in / have
		// conversed), OR the thread is rooted on our own message (we started
		// it — its first reply may arrive before any thread history exists).
		threadSession := fmt.Sprintf("%s/%s#%s", p.TeamID, ev.Channel, threadTs)
		if c.threadEngaged(ctx, threadSession) {
			return threadTs, true
		}
		if _, rootAuthor, err := c.fetchSlackMessage(ctx, inst, ev.Channel, threadTs); err == nil {
			if bot := p.botUserID(); bot != "" && rootAuthor == bot {
				return threadTs, true
			}
		}
		return threadTs, false
	}
	// Top level: ours only if the file's own message tagged us. file_shared has
	// no text, so fetch the message.
	text, _, err := c.fetchSlackMessage(ctx, inst, ev.Channel, msgTs)
	if err != nil {
		c.logger.Debug().Err(err).Str("file_id", meta.ID).
			Msg("slack: file gate: message fetch failed; dropping")
		return "", false
	}
	return ChannelSessionThreadRoot, textMentionsBot(text, p.botUserID())
}

// textMentionsBot reports whether a message body tags the bot — the encoded
// mention <@BOTID> or the literal "@vornik" that mentionsVornik catches.
func textMentionsBot(text, botID string) bool {
	if mentionsVornik(text) {
		return true
	}
	return botID != "" && strings.Contains(text, "<@"+botID+">")
}

// fetchSlackMessage returns the text + author of a single channel message (by
// ts) via conversations.history. Used to detect a mention on a top-level image
// (whose file_shared delivery carries no text) and the author of a thread root
// (to recognise a thread the bot itself started).
func (c *Channel) fetchSlackMessage(ctx context.Context, inst *installation, channelID, ts string) (text, user string, err error) {
	messages, err := c.readSlackMessages(ctx, inst, "conversations.history",
		url.Values{"channel": {channelID}, "latest": {ts}, "oldest": {ts}, "inclusive": {"true"}, "limit": {"1"}})
	if err != nil || len(messages) == 0 {
		return "", "", err
	}
	return messages[0].Text, messages[0].User, nil
}

// threadMessageText is the text of one message inside a thread, which
// conversations.history does not return; "" when Slack does not name it.
func (c *Channel) threadMessageText(ctx context.Context, inst *installation, channelID, threadTs, ts string) (string, error) {
	// The thread's first message can come along whatever the range, so the limit
	// leaves room for it and the message is picked by its ts.
	messages, err := c.readSlackMessages(ctx, inst, "conversations.replies",
		url.Values{"channel": {channelID}, "ts": {threadTs}, "latest": {ts}, "oldest": {ts}, "inclusive": {"true"}, "limit": {"2"}})
	for _, m := range messages {
		if m.Ts == ts {
			return m.Text, nil
		}
	}
	return "", err
}

type slackMessage struct {
	Ts   string `json:"ts"`
	Text string `json:"text"`
	User string `json:"user"`
}

func (c *Channel) readSlackMessages(ctx context.Context, inst *installation, method string, query url.Values) ([]slackMessage, error) {
	if strings.TrimSpace(inst.botToken) == "" {
		return nil, fmt.Errorf("slack channel: no bot token for team %q", inst.teamID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBaseURL+"/"+method+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+inst.botToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s HTTP %d", method, resp.StatusCode)
	}
	var out struct {
		OK       bool           `json:"ok"`
		Messages []slackMessage `json:"messages"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSlackMessagesBytes)).Decode(&out); err != nil {
		return nil, err
	}
	if !out.OK {
		return nil, nil
	}
	return out.Messages, nil
}

// maxSlackMessagesBytes bounds the answer that carries one or two messages.
const maxSlackMessagesBytes = 4 << 20

// BACKLOG 2026-07-30: a photo posted to Slack was fetched and then thrown away.
// handleFileSharedEvent dropped everything failing isAudioMime with "not audio;
// ignoring (v1 slice scope)", even though the project has a vision role and files:read
// was already granted. Nothing on the Slack side had to change — the limit was in the
// binary, not the manifest.
//
// An image now rides on the turn as a conversation.Attachment, which is the seam the
// media-routing work already built: the dispatcher classifies it, inlines the pixels
// when the model can see them, and hands over to the vision role when it cannot.
// see LLD § https://docs.vornik.io §4.3

// imageMIMEs are the prefixes this channel treats as an image worth carrying. Broader
// than the dispatcher's inline allowlist ON PURPOSE: mediakind decides what a file IS
// and the dispatcher decides what it is willing to hand a provider, so a HEIC should
// arrive and hand over to the vision role rather than be silently dropped here.
var imageMIMEs = []string{"image/"}

// isImageMime reports whether a MIME names an image. Case-insensitive.
func isImageMime(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(mime))
	if m == "" {
		return false
	}
	for _, prefix := range imageMIMEs {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// channelRefPrefix namespaces the Attachment.ChannelRef this package issues.
//
// The shape is `slack:<team_id>:<url_private_download>`. The team id has to be in there
// because FetchAttachment receives ONLY the attachment — it has no session and no
// installation — and a Slack url_private is not publicly readable, so the call has to
// resolve which workspace's bot token may be spent on it.
//
// It also must not look like a filesystem path: the dispatcher resolves a ChannelRef as
// a host path FIRST and only falls through to the channel's fetcher, so a ref starting
// with "/" would be read off the daemon's own disk.
const channelRefPrefix = "slack:"

// imageChannelRef encodes the fetch coordinates for one Slack file.
func imageChannelRef(teamID, downloadURL string) string {
	return channelRefPrefix + teamID + ":" + downloadURL
}

// parseImageChannelRef splits a ref back into team id and URL.
func parseImageChannelRef(ref string) (teamID, downloadURL string, err error) {
	rest, ok := strings.CutPrefix(ref, channelRefPrefix)
	if !ok {
		return "", "", fmt.Errorf("slack channel: attachment ref %q is not a Slack ref", ref)
	}
	teamID, downloadURL, ok = strings.Cut(rest, ":")
	if !ok || strings.TrimSpace(teamID) == "" || strings.TrimSpace(downloadURL) == "" {
		return "", "", fmt.Errorf("slack channel: attachment ref %q is malformed", ref)
	}
	return teamID, downloadURL, nil
}

// checkSlackFileURL refuses a file URL the bot token must not be sent to.
// Every fetch that carries the token calls it first (the image attachment
// and the voice download). The host is pinned: an https Slack host
// (slack.com or a subdomain, such as files.slack.com), or the configured
// API host under the configured API scheme (tests, enterprise grids).
// Before 2026-12-06 any https host passed (CodeQL go/request-forgery, CE
// alert #115); the voice download was pinned only on 2026-12-07. Before
// 2026-12-16 the configured host passed under any scheme, so
// http://slack.com/... passed in production (GitHub #1108).
func (c *Channel) checkSlackFileURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("slack channel: file URL %q: %w", raw, err)
	}
	allowed := c.isConfiguredAPIURL(parsed) || (parsed.Scheme == "https" && isSlackHost(parsed.Hostname()))
	if parsed.Host == "" || !allowed {
		// Name what is allowed (GitHub #1150 E1-F7): https on slack.com or a
		// subdomain, or the configured API base's scheme and host.
		return fmt.Errorf("slack channel: file URL %q is neither https://slack.com (or a subdomain) nor the configured API host %s", raw, c.configuredAPIOrigin())
	}
	return nil
}

// isSlackHost reports whether host is slack.com or one of its subdomains.
func isSlackHost(host string) bool {
	host = strings.ToLower(host)
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com")
}

// isConfiguredAPIURL reports whether u has the scheme and host of the
// channel's configured Slack API base URL.
//
// This is the plaintext-http seam, and it is deliberately narrow: it admits
// exactly the stub server a test injected via Config.APIBaseURL, because
// that server also serves the file download. In production APIBaseURL is
// https://slack.com/api, so only https URLs qualify.
func (c *Channel) isConfiguredAPIURL(u *url.URL) bool {
	base, err := url.Parse(c.apiBaseURL)
	if err != nil || base.Host == "" {
		return false
	}
	return strings.EqualFold(base.Scheme, u.Scheme) && base.Host == u.Host
}

// dispatchImageFile turns a file_shared image into a ChannelMessage carrying one
// attachment, and hands it to the bound Receiver.
//
// The bytes are NOT fetched here. The dispatcher decides whether it needs them at all —
// a model that cannot see gets a handover instead — and it enforces the per-image and
// per-turn byte caps while fetching. Downloading eagerly would spend bandwidth on every
// image and then discard most of it.
func (c *Channel) dispatchImageFile(ctx context.Context, p eventPayload, inst *installation, meta *slackFile) {
	ev := p.Event

	// Apply the same engagement gate the text path uses. Without it the bot
	// described ANY image in an allow-listed channel — including one posted in
	// an unrelated thread — and answered on the main channel because
	// file_shared carries no thread_ts (operator report 2026-08-01).
	threadRoot, allowed := c.fileEngagement(ctx, p, inst, meta)
	if !allowed {
		c.logger.Debug().
			Str("event_id", p.EventID).
			Str("file_id", meta.ID).
			Str("channel", ev.Channel).
			Msg("slack: shared image not addressed to us (no mention, not an engaged thread); dropping")
		return
	}

	downloadURL := meta.URLPrivateDownload
	if downloadURL == "" {
		downloadURL = meta.URLPrivate
	}
	if strings.TrimSpace(downloadURL) == "" {
		c.logger.Warn().Str("file_id", meta.ID).
			Msg("slack: image file_shared carries no download URL; dropping")
		return
	}

	// threadRoot came from the gate: the real thread_ts in a thread, or "main"
	// at channel level — so the reply threads where the human posted instead of
	// defaulting to the channel.
	sessionID := fmt.Sprintf("%s/%s#%s", p.TeamID, ev.Channel, threadRoot)
	realThreadTs := ""
	if threadRoot != ChannelSessionThreadRoot {
		realThreadTs = threadRoot
	}

	name := strings.TrimSpace(meta.Name)
	if name == "" {
		name = meta.ID
	}
	// file_shared does not carry the comment posted alongside the file, so there is no
	// user prompt to pass on. Naming the file is honest and gives the lead something to
	// refer to; the media layer appends its own note about what it did with the pixels.
	text := "(shared an image: " + name + ")"

	msg := conversation.ChannelMessage{
		Source:    channelName,
		ID:        ev.Ts,
		SessionID: sessionID,
		SpeakerID: ev.User,
		Text:      text,
		ThreadID:  realThreadTs,
		Timestamp: c.clock(),
		Attachments: []conversation.Attachment{{
			Name:       name,
			MimeType:   meta.Mimetype,
			SizeBytes:  meta.Size,
			ChannelRef: imageChannelRef(p.TeamID, downloadURL),
		}},
		ChannelSpecific: map[string]string{
			"team_id":      p.TeamID,
			"channel_id":   ev.Channel,
			"channel_type": ev.ChannelType,
			"thread_ts":    realThreadTs,
			"event_id":     p.EventID,
			"event_type":   "file_shared",
			"project_id":   inst.projectID,
			"file_id":      meta.ID,
			"file_mime":    meta.Mimetype,
		},
	}
	c.recordSession(sessionID, channelTitleFromPayload(p), ev.User, msg.Timestamp, inst)
	c.beginProgressSignal(ctx, sessionID)

	c.recvMu.RLock()
	recvAny := c.recv
	c.recvMu.RUnlock()
	recv, ok := recvAny.(conversation.Receiver)
	if !ok || recv == nil {
		c.logger.Warn().Str("event_id", p.EventID).
			Msg("slack: image received but no Receiver bound; dropping")
		return
	}
	c.receive(ctx, recv, msg, "image")
}

// FetchAttachment implements conversation.AttachmentFetcher so the dispatcher's vision
// path can resolve a Slack image's bytes on demand, authenticated with the owning
// installation's bot token.
//
// Refs are validated rather than trusted: the ref names the workspace whose token pays
// for the call, and the URL must be an https Slack-hosted address. An attachment
// reaches here having ridden in on a ChannelMessage, and a channel-private ref is
// exactly the kind of string that must not become an arbitrary outbound GET — let alone
// a file:// read of the daemon's own disk.
func (c *Channel) FetchAttachment(ctx context.Context, a conversation.Attachment) (io.ReadCloser, error) {
	teamID, downloadURL, err := parseImageChannelRef(a.ChannelRef)
	if err != nil {
		return nil, err
	}
	inst, ok := c.installationsByID[teamID]
	if !ok {
		return nil, fmt.Errorf("%w: team_id %q not configured", ErrUnknownSession, teamID)
	}
	if strings.TrimSpace(inst.botToken) == "" {
		return nil, ErrOutboundNotConfigured
	}
	if err := c.checkSlackFileURL(downloadURL); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+inst.botToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("slack channel: attachment fetch: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("slack channel: attachment fetch HTTP %d", resp.StatusCode)
	}
	// The caller caps the read (MaxBytesPerImage) — returning the stream rather than
	// bytes is what lets it do that without this function guessing a limit.
	return resp.Body, nil
}

// configuredAPIOrigin is the configured API base's scheme://host, for
// messages; "" when it does not parse.
func (c *Channel) configuredAPIOrigin() string {
	u, err := url.Parse(c.apiBaseURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
