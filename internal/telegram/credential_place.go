package telegram

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"vornik.io/vornik/internal/codespan"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcred"
)

// credential_place.go: "what was the password?", asked later (GitHub #1383;
// tool-credential-carryover design, "Asked for later"). The model never sees a
// captured value. It is told to write a placeholder that names the task, and
// the value goes in here, when the answer is sent.

// credentialPlaceRE finds a placeholder, with the backticks around it.
var credentialPlaceRE = regexp.MustCompile("`{0,3}\\[CREDENTIAL:([A-Za-z0-9_-]+)\\]`{0,3}")

// joinsAddressRE matches text that continues the word before it, as in
// "[CREDENTIAL:x].host.example" or "[CREDENTIAL:x]@host".
var joinsAddressRE = regexp.MustCompile(`^(?:[\pL\pN/@=&%#_-]|\.[\pL\pN])`)

// credentialWithheld stands where a value may not be shown.
const credentialWithheld = "(not shown here: open the task page)"

// CredentialNote tells the model that a task issued a value for the person in
// chatID, and how to give it to them. It holds no value. It is "" when there
// is none, or when this chat may not read it.
func (b *Bot) CredentialNote(ctx context.Context, chatID int64, taskID string) string {
	creds := b.credentialsForChat(ctx, chatID, taskID)
	if len(creds) == 0 {
		return ""
	}
	var labels []string
	for _, c := range creds {
		if !slices.Contains(labels, c.Label) {
			labels = append(labels, c.Label)
		}
	}
	return "\nThis task issued a value for the person: " + strings.Join(labels, ", ") +
		". You cannot see it, and any copy above is redacted. To give it to them, write [CREDENTIAL:" + taskID +
		"] in its place, as a word of its own and never inside a link. They will read the value there.\n"
}

// fillCredentials puts the values in place of the placeholders in an answer.
// A placeholder that is part of a link or a host name is never filled: opening
// it would carry the value to whoever serves it.
func (b *Bot) fillCredentials(ctx context.Context, chatID int64, text string) string {
	var out strings.Builder
	last := 0
	for _, loc := range credentialPlaceRE.FindAllStringSubmatchIndex(text, -1) {
		out.WriteString(text[last:loc[0]])
		last = loc[1]
		before := text[strings.LastIndexAny(text[:loc[0]], " \t\n")+1 : loc[0]]
		creds := b.credentialsForChat(ctx, chatID, text[loc[2]:loc[3]])
		if len(creds) == 0 || strings.ContainsAny(before, "/.?=&#%@") || strings.Contains(before, "](") || joinsAddressRE.MatchString(text[loc[1]:]) {
			out.WriteString(credentialWithheld)
			continue
		}
		for i, c := range creds {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(taskcred.Mark + " " + codespan.Quote(c.Value))
			if len(creds) > 1 {
				out.WriteString(" (" + strings.TrimSpace(c.Label+" "+c.ArtifactURL) + ")")
			}
		}
	}
	out.WriteString(text[last:])
	return out.String()
}

// credentialsForChat reads a task's values for one chat: only a private chat
// (#518), and only when its person may access the task's project.
func (b *Bot) credentialsForChat(ctx context.Context, chatID int64, taskID string) []*persistence.TaskCredential {
	if chatID <= 0 || b.taskCredentialRepo == nil || b.taskRepo == nil {
		return nil
	}
	task, err := b.taskRepo.Get(ctx, taskID)
	// A private chat's id is its person's id.
	if err != nil || task == nil || !b.UserCanAccessProject(chatID, task.ProjectID) {
		return nil
	}
	return b.taskCredentials(ctx, task)
}

// taskCredentials returns the values a task issued.
func (b *Bot) taskCredentials(ctx context.Context, task *persistence.Task) []*persistence.TaskCredential {
	var children taskcred.Children
	if b.taskRepo != nil {
		children = b.taskRepo
	}
	creds, err := taskcred.ForTask(ctx, b.taskCredentialRepo, children, task)
	if err != nil {
		b.logger.Warn().Err(err).Str("task_id", task.ID).Msg("telegram: failed to load task credentials")
	}
	return creds
}
