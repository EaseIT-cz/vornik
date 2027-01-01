// Package startedby says who started a task: the person, else the key, else the
// source (GitHub #1224). It stores nothing. It reads what the task recorded when
// it was created and looks the person up at that moment, so a name disappears
// with the account. The rules and who may see a name are in
// https://docs.vornik.io, "who started a task".
package startedby

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"vornik.io/vornik/internal/actor"
	"vornik.io/vornik/internal/chatorigin"
	"vornik.io/vornik/internal/persistence"
)

// maxSteps bounds the walk from a task to the first task of its line.
const maxSteps = 16

// warmKeyNamePrefix is taskkeys.WarmAgentKeyNamePrefix, and agentKeyIDPrefix
// the id prefix of the keys the daemon mints for its own agents. The id outlives
// the key, which is deleted when its task ends.
const (
	warmKeyNamePrefix = "agent:warm_"
	agentKeyIDPrefix  = "key_"
)

// Resolver reads the records behind a task. A nil field is a store this daemon
// does not have; what it would add is left out.
type Resolver struct {
	Tasks     taskGetter
	Keys      keyGetter
	People    peopleLister
	Chats     chatGetter
	Reminders reminderGetter
}

type taskGetter interface {
	Get(ctx context.Context, id string) (*persistence.Task, error)
}
type keyGetter interface {
	GetByID(ctx context.Context, keyID string) (*persistence.APIKey, error)
}
type peopleLister interface {
	ListUsers(ctx context.Context) ([]persistence.UserAdminView, error)
}
type chatGetter interface {
	GetByID(ctx context.Context, id string) (*persistence.ChatAuditEntry, error)
}
type reminderGetter interface {
	Get(ctx context.Context, id string) (*persistence.Reminder, error)
}

// Viewer is what the reader may see. The zero value sees no name, no key and no
// link. api.StartedByViewer builds it.
type Viewer struct {
	// Names: may read the accounts page, so may read a person's name.
	Names bool
	// Missions: may open a mission.
	Missions bool
	// UserID is the reader's own account, "" for a key.
	UserID string
	// Project reports whether the reader may open that project.
	Project func(projectID string) bool
}

func (v Viewer) mayOpen(projectID string) bool { return v.Project != nil && v.Project(projectID) }

// Starter is the answer. Person, Key and Source are its parts, each empty when
// it is not known; Text is the whole of it as a sentence without a full stop.
type Starter struct {
	Text   string `json:"text"`
	Person string `json:"person,omitempty"`
	Key    string `json:"key,omitempty"`
	Source string `json:"source,omitempty"`
	// Note says why the person is missing or what is uncertain.
	Note string `json:"note,omitempty"`
	// TaskID and MissionID are what started it, when the reader may open them.
	TaskID    string `json:"taskId,omitempty"`
	MissionID string `json:"missionId,omitempty"`
}

// Short is the one part a list has room for.
func (s Starter) Short() string {
	switch {
	case s.Person != "":
		return s.Person
	case s.Key != "":
		return capital(s.Key)
	case s.Source != "":
		return capital(s.Source)
	}
	return s.Text
}

// For answers for each task, by task id. Each record is read at most once.
func (r Resolver) For(ctx context.Context, v Viewer, tasks ...*persistence.Task) map[string]Starter {
	l := &lookup{ctx: ctx, r: r, v: v, tasks: map[string]*persistence.Task{}, keys: map[string]keyRead{},
		chats: map[string]*persistence.ChatAuditEntry{}, reminders: map[string]*persistence.Reminder{}}
	for _, t := range tasks {
		if t != nil {
			l.tasks[t.ID] = t
		}
	}
	out := make(map[string]Starter, len(tasks))
	for _, t := range tasks {
		if t != nil {
			out[t.ID] = l.starter(t)
		}
	}
	return out
}

type keyRead struct {
	key  *persistence.APIKey
	gone bool // the key does not exist; false with a nil key is a failed read
}

// lookup is one For call: the records read so far.
type lookup struct {
	ctx       context.Context
	r         Resolver
	v         Viewer
	tasks     map[string]*persistence.Task
	keys      map[string]keyRead
	chats     map[string]*persistence.ChatAuditEntry
	reminders map[string]*persistence.Reminder

	peopleRead   bool
	peopleFailed bool
	users        map[string]persistence.UserAdminView
	owners       map[string]string // "<channel>:<external id>" -> user id
}

func (l *lookup) starter(t *persistence.Task) Starter {
	first := t
	if derived(t) {
		first = l.firstOfLine(t)
	}
	s := Starter{Source: l.source(first)}
	l.who(&s, first)
	a := actorOf(first)
	if a == actor.Mission && first.MissionID != nil && l.v.Missions {
		s.MissionID = *first.MissionID
	}
	switch {
	case derived(t):
		s.Source = "another task"
		if parent := l.openable(*t.ParentTaskID); parent != nil {
			s.TaskID = parent.ID
		}
	case a == actor.CrossProjectCall && t.ParentTaskID != nil:
		if caller := l.openable(*t.ParentTaskID); caller != nil {
			s.Source = "a task of the project " + clean(caller.ProjectID)
			s.TaskID = caller.ID
		}
	case isReplay(t) && t.ParentTaskID != nil:
		if original := l.openable(*t.ParentTaskID); original != nil {
			s.TaskID = original.ID
		}
	}
	s.Text = sentence(s)
	return s
}

// derived reports a task that a task of the same project started, so that its
// starter is the starter of that task.
func derived(t *persistence.Task) bool {
	if t.ParentTaskID == nil || *t.ParentTaskID == "" {
		return false
	}
	if actorOf(t) == actor.CrossProjectCall || isReplay(t) {
		return false
	}
	switch t.GoalOrigin {
	case persistence.TaskGoalOriginCallProject, persistence.TaskGoalOriginSpawnProject:
		return false
	}
	switch t.CreationSource {
	case persistence.TaskCreationSourceDelegation, persistence.TaskCreationSourceCheckpoint,
		persistence.TaskCreationSourceRoute:
		return true
	}
	return false
}

// firstOfLine walks up to the task that began t's line, within t's project. It
// stops at the last task it can read, which carries the inherited actor.
func (l *lookup) firstOfLine(t *persistence.Task) *persistence.Task {
	at := t
	for range maxSteps {
		if !derived(at) {
			return at
		}
		parent := l.task(*at.ParentTaskID)
		if parent == nil || parent.ProjectID != t.ProjectID {
			return at
		}
		at = parent
	}
	return at
}

// who fills in the person and the key.
func (l *lookup) who(s *Starter, t *persistence.Task) {
	a := actorOf(t)
	keyID := ""
	if t.CreatedByAPIKeyID != nil {
		keyID = *t.CreatedByAPIKeyID // follows a rotation; the actor does not
	}
	if keyID == "" && a.Kind == actor.KindAPIKey {
		keyID = a.ID
	}
	switch {
	case a == actor.CrossProjectCall:
		// The person who caused the caller's work has no relation to this project.
	case a.Kind == actor.KindUser:
		l.person(s, a.ID)
	case keyID != "":
		l.key(s, keyID, t.ProjectID)
	case fromConfiguredKey(a):
		s.Key = "a key from the server's configuration"
		s.Note = "Such a key belongs to no account."
	case a.Kind == actor.KindAnonymous:
		s.Note = "Sign-in was off, so no person was recorded."
	case t.CreationSource == persistence.TaskCreationSourceScheduled:
		l.reminderOwner(s, t)
	case a.IsZero() && isChat(t):
		l.speaker(s, t)
	case a.IsZero() && persistence.GoalOriginSurface(t.GoalOrigin) == persistence.TaskGoalOriginUI,
		a.IsZero() && persistence.GoalOriginSurface(t.GoalOrigin) == persistence.TaskGoalOriginREST:
		s.Note = "No person or key was recorded."
	}
}

// person names an account to a reader who may read it.
func (l *lookup) person(s *Starter, userID string) {
	if userID == l.v.UserID {
		s.Person = "You"
		return
	}
	if !l.v.Names {
		s.Person = "Another person"
		return
	}
	l.readPeople()
	u, known := l.users[userID]
	switch {
	case l.peopleFailed || l.r.People == nil:
		s.Person, s.Note = "A person", "The account could not be read."
	case !known || u.Disabled || len(u.Identities) == 0:
		// No sign-in left is a removal too: an erasure deletes user_identities
		// and leaves users.display_name.
		s.Person = "A removed person"
	case clean(u.DisplayName) == "":
		s.Person, s.Note = "A person", "The account has no name."
	default:
		s.Person = clean(u.DisplayName)
	}
}

func (l *lookup) key(s *Starter, keyID, projectID string) {
	read := l.keyByID(keyID)
	k := read.key
	switch {
	case k == nil && strings.HasPrefix(keyID, agentKeyIDPrefix),
		k != nil && (strings.HasPrefix(k.Name, persistence.TaskKeyNamePrefix) || strings.HasPrefix(k.Name, warmKeyNamePrefix)):
		s.Source = "another task"
		return
	case k == nil && read.gone:
		s.Key = "a key that was removed"
	case k == nil:
		s.Key, s.Note = "a key", "The key could not be read."
	case k.ProjectID != projectID && !l.v.mayOpen(k.ProjectID):
		s.Key = "a key of another project"
	default:
		s.Key = "key " + clean(k.Name)
		if k.KeyPrefix != "" {
			s.Key += " (" + clean(k.KeyPrefix) + "…)"
		}
	}
	if !l.v.Names && l.v.UserID == "" {
		return // this reader gets neither a name nor "You"
	}
	owner := l.owner("api_key", keyID)
	switch {
	case owner != "" && (l.v.Names || owner == l.v.UserID):
		l.person(s, owner)
	case owner == "" && l.v.Names && k != nil:
		l.minter(s, k)
	}
}

// minter notes who created a key nobody owns. The creator is not always the
// person who uses it, so this is a note and never the person.
func (l *lookup) minter(s *Starter, k *persistence.APIKey) {
	userID, fromConsole := strings.CutPrefix(k.CreatedBy, "console:")
	if !fromConsole || s.Note != "" {
		return
	}
	if u, ok := l.users[userID]; ok && !u.Disabled && len(u.Identities) > 0 && clean(u.DisplayName) != "" {
		s.Note = clean(u.DisplayName) + " created this key. It has no owner."
	}
}

// speaker finds the person behind a chat turn. Only Telegram and Slack prove
// who the speaker is, and only a linked account names a person.
func (l *lookup) speaker(s *Starter, t *persistence.Task) {
	row := l.chat(t)
	if row == nil {
		s.Note = "The person was not recorded."
		return
	}
	l.linked(s, row.UserID)
}

func (l *lookup) reminderOwner(s *Starter, t *persistence.Task) {
	rem := l.reminder(t)
	// Outside a chat the operator id is what the caller typed.
	if rem == nil || rem.CreatedVia != "chat" {
		return
	}
	l.linked(s, rem.OperatorID)
}

// linked names the account a chat identity ("telegram:123") is linked to.
func (l *lookup) linked(s *Starter, chatID string) {
	channel, id, _ := strings.Cut(chatID, ":")
	if id == "" || channel != "telegram" && channel != "slack" {
		return
	}
	if !l.v.Names && l.v.UserID == "" {
		return
	}
	userID := l.owner(channel, id)
	switch {
	case userID != "" && (l.v.Names || userID == l.v.UserID):
		l.person(s, userID)
	case l.v.Names && l.peopleFailed:
		s.Note = "The accounts could not be read."
	case l.v.Names:
		s.Note = "This chat identity is not linked to an account."
	}
}

// originWords names each goal origin; the rest (chat, replays, webhooks by name)
// needs more than the origin.
var originWords = map[string]string{
	persistence.TaskGoalOriginREST:         "the API",
	persistence.TaskGoalOriginCompanion:    "a companion app",
	persistence.TaskGoalOriginBroker:       "a companion app",
	persistence.TaskGoalOriginUI:           "the console",
	persistence.TaskGoalOriginAutonomy:     "autonomy",
	persistence.TaskGoalOriginDoctor:       "the project check",
	persistence.TaskGoalOriginReminder:     "a schedule",
	persistence.TaskGoalOriginWebhook:      "a webhook",
	persistence.TaskGoalOriginGitHub:       "a GitHub event",
	persistence.TaskGoalOriginGitHubCI:     "a GitHub check result",
	persistence.TaskGoalOriginA2A:          "another agent (A2A)",
	persistence.TaskGoalOriginMission:      "a mission",
	persistence.TaskGoalOriginCheckpoint:   "another task",
	persistence.TaskGoalOriginRoute:        "another task",
	persistence.TaskGoalOriginDelegation:   "another task",
	persistence.TaskGoalOriginSpawnProject: "another project",
	persistence.TaskGoalOriginCallProject:  "another project",
}

// creationWords names the creation sources that say enough by themselves, for a
// row from before goal_origin (migration 230).
var creationWords = map[persistence.TaskCreationSource]string{
	persistence.TaskCreationSourceAutonomous: "autonomy",
	persistence.TaskCreationSourceA2A:        "another agent (A2A)",
	persistence.TaskCreationSourceCompanion:  "a companion app",
	persistence.TaskCreationSourceDelegation: "another task",
	persistence.TaskCreationSourceCheckpoint: "another task",
	persistence.TaskCreationSourceRoute:      "another task",
}

var chatWords = map[string]string{
	"telegram": "a Telegram chat",
	"slack":    "a Slack chat",
	"email":    "an email",
	"web-chat": "the console chat",
}

// source names the way in, "" when nothing says it.
func (l *lookup) source(t *persistence.Task) string {
	a := actorOf(t)
	webhook, isWebhook := strings.CutPrefix(a.ID, "webhook:")
	switch {
	case a == actor.Mission:
		return "a mission"
	case a == actor.CrossProjectCall:
		return "another project"
	case a.Kind == actor.KindSystem && isWebhook:
		return "the webhook " + clean(webhook)
	case isReplay(t):
		return "a replay of another task"
	case t.CreationSource == persistence.TaskCreationSourceScheduled:
		return "a schedule"
	case t.CreationSource == persistence.TaskCreationSourceHandover:
		return "a hand-over from another task"
	case isChat(t):
		return l.chatSource(t)
	case t.GoalOrigin != "":
		return originWords[persistence.GoalOriginSurface(t.GoalOrigin)]
	}
	return creationWords[t.CreationSource]
}

func (l *lookup) chatSource(t *persistence.Task) string {
	if row := l.chat(t); row != nil {
		channel, _ := chatorigin.DecodeChatID(row.ChatID)
		if words := chatWords[channel]; words != "" {
			return words
		}
	}
	return "a chat"
}

// fromConfiguredKey reports a key of the server's configuration, which
// api.TaskPrincipal records by its kind and hash.
func fromConfiguredKey(a actor.Actor) bool {
	kind, _, _ := strings.Cut(a.ID, ":")
	return a.Kind == actor.KindSystem && (kind == "operator_key" || kind == "static_key")
}

func isReplay(t *persistence.Task) bool {
	return actorOf(t) == actor.Counterfactual || persistence.IsReplayGoalOrigin(t.GoalOrigin) ||
		t.CreationSource == persistence.TaskCreationSourceFork
}

func isChat(t *persistence.Task) bool {
	return t.GoalOrigin == persistence.TaskGoalOriginChat || t.GoalOrigin == "" && t.ChatTurnID != nil && *t.ChatTurnID != ""
}

func actorOf(t *persistence.Task) actor.Actor {
	if t.CreatedByActor == nil {
		return actor.Actor{}
	}
	a, _ := actor.Parse(*t.CreatedByActor) // unreadable is not recorded
	return a
}

func sentence(s Starter) string {
	who := s.Person
	if s.Key != "" {
		if who == "" {
			who = capital(s.Key)
		} else {
			who += ", with " + s.Key
		}
	}
	switch {
	case who == "" && s.Source == "":
		return "Not recorded"
	case who == "":
		return capital(s.Source)
	case s.Source == "":
		return who
	}
	return who + ", through " + s.Source
}

func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// clean drops characters that do not print, direction overrides among them:
// people choose these names, and a terminal prints them.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s))
}

// readPeople loads the accounts once.
func (l *lookup) readPeople() {
	if l.peopleRead || l.r.People == nil {
		return
	}
	l.peopleRead = true
	views, err := l.r.People.ListUsers(l.ctx)
	if err != nil {
		l.peopleFailed = true
		return
	}
	l.users, l.owners = map[string]persistence.UserAdminView{}, map[string]string{}
	for _, u := range views {
		l.users[u.UserID] = u
		for _, id := range u.Identities {
			l.owners[id.Channel+":"+id.ExternalID] = u.UserID
		}
	}
}

func (l *lookup) owner(channel, externalID string) string {
	l.readPeople()
	return l.owners[channel+":"+externalID]
}

func (l *lookup) task(id string) *persistence.Task {
	t, seen := l.tasks[id]
	if !seen && l.r.Tasks != nil {
		if got, err := l.r.Tasks.Get(l.ctx, id); err == nil {
			t = got
		}
		l.tasks[id] = t
	}
	return t
}

// openable is the task when it exists and the reader may open its project, so
// that no answer names a task of a project closed to the reader.
func (l *lookup) openable(id string) *persistence.Task {
	if t := l.task(id); t != nil && l.v.mayOpen(t.ProjectID) {
		return t
	}
	return nil
}

func (l *lookup) keyByID(id string) keyRead {
	read, seen := l.keys[id]
	if !seen && l.r.Keys != nil {
		k, err := l.r.Keys.GetByID(l.ctx, id)
		if err == nil {
			read.key = k
		}
		read.gone = errors.Is(err, persistence.ErrAPIKeyNotFound)
		l.keys[id] = read
	}
	return read
}

func (l *lookup) chat(t *persistence.Task) *persistence.ChatAuditEntry {
	if t.ChatTurnID == nil || *t.ChatTurnID == "" || l.r.Chats == nil {
		return nil
	}
	row, seen := l.chats[*t.ChatTurnID]
	if !seen {
		if got, err := l.r.Chats.GetByID(l.ctx, *t.ChatTurnID); err == nil {
			row = got
		}
		l.chats[*t.ChatTurnID] = row
	}
	return row
}

func (l *lookup) reminder(t *persistence.Task) *persistence.Reminder {
	if t.GoalOrigin != persistence.TaskGoalOriginReminder || l.r.Reminders == nil {
		return nil
	}
	var payload struct {
		Context struct {
			ID string `json:"scheduled_reminder_id"`
		} `json:"context"`
	}
	if json.Unmarshal(t.Payload, &payload) != nil || payload.Context.ID == "" {
		return nil
	}
	rem, seen := l.reminders[payload.Context.ID]
	if !seen {
		if got, err := l.r.Reminders.Get(l.ctx, payload.Context.ID); err == nil {
			rem = got
		}
		l.reminders[payload.Context.ID] = rem
	}
	return rem
}
