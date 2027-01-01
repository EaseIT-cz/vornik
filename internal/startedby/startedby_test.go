package startedby

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/taskkeys"
)

type stores struct {
	tasks     map[string]*persistence.Task
	keys      map[string]*persistence.APIKey
	users     []persistence.UserAdminView
	usersErr  error
	keyErr    error
	chats     map[string]*persistence.ChatAuditEntry
	userReads int
	taskReads int
}

type taskStore struct{ *stores }
type keyStore struct{ *stores }
type chatStore struct{ *stores }
type reminderStore map[string]*persistence.Reminder

func (s taskStore) Get(_ context.Context, id string) (*persistence.Task, error) {
	s.taskReads++
	if t := s.tasks[id]; t != nil {
		return t, nil
	}
	return nil, persistence.ErrNotFound
}
func (s keyStore) GetByID(_ context.Context, id string) (*persistence.APIKey, error) {
	if s.keyErr != nil {
		return nil, s.keyErr
	}
	if k := s.keys[id]; k != nil {
		return k, nil
	}
	return nil, persistence.ErrAPIKeyNotFound
}
func (s *stores) ListUsers(context.Context) ([]persistence.UserAdminView, error) {
	s.userReads++
	return s.users, s.usersErr
}
func (s chatStore) GetByID(_ context.Context, id string) (*persistence.ChatAuditEntry, error) {
	if c := s.chats[id]; c != nil {
		return c, nil
	}
	return nil, persistence.ErrNotFound
}
func (s reminderStore) Get(_ context.Context, id string) (*persistence.Reminder, error) {
	if r := s[id]; r != nil {
		return r, nil
	}
	return nil, persistence.ErrNotFound
}

// The doubles answer an absent row as the real stores do.
func TestStoresMissAsTheRealOnesDo(t *testing.T) {
	s, r := fixture()
	repotest.AssertMissRepo(t, "TaskRepository.Get", taskStore{s}.Get)
	repotest.AssertMissRepo(t, "ChatAuditRepository.GetByID", chatStore{s}.GetByID)
	repotest.AssertMissRepo(t, "ReminderRepository.Get", r.Reminders.Get)
}

func ids(channel, id string) []persistence.UserIdentityRef {
	return []persistence.UserIdentityRef{{Channel: channel, ExternalID: id}}
}

func fixture() (*stores, Resolver) {
	s := &stores{
		tasks: map[string]*persistence.Task{},
		keys: map[string]*persistence.APIKey{
			"akey_owned":  {ID: "akey_owned", ProjectID: "p", Name: "laptop", KeyPrefix: "sk-ab"},
			"akey_minted": {ID: "akey_minted", ProjectID: "p", Name: "ci", KeyPrefix: "sk-cd", CreatedBy: "console:u_ada"},
			"akey_other":  {ID: "akey_other", ProjectID: "q", Name: "secret-plan"},
			"key_agent":   {ID: "key_agent", ProjectID: "p", Name: persistence.TaskKeyNamePrefix + "1"},
			"key_warm":    {ID: "key_warm", ProjectID: "p", Name: warmKeyNamePrefix + "p:coder"},
		},
		users: []persistence.UserAdminView{
			{UserID: "u_ada", DisplayName: "Ada", Identities: ids("api_key", "akey_owned")},
			{UserID: "u_tel", DisplayName: "Tel", Identities: ids("telegram", "123")},
			{UserID: "u_off", DisplayName: "Offboarded", Disabled: true, Identities: ids("github", "9")},
			{UserID: "u_erased", DisplayName: "Erased Name"},
			{UserID: "u_ctl", DisplayName: "Eve\x1b[2J\u202e", Identities: ids("github", "8")},
			{UserID: "u_blank", Identities: ids("github", "7")},
		},
		chats: map[string]*persistence.ChatAuditEntry{
			"c_tel":      {ChatID: "123", UserID: "telegram:123"},
			"c_unlinked": {ChatID: "slack:C1", UserID: "slack:U9"},
			"c_mail":     {ChatID: "email:x", UserID: "email:someone"},
		},
	}
	return s, Resolver{Tasks: taskStore{s}, Keys: keyStore{s}, People: s, Chats: chatStore{s}, Reminders: reminderStore{
		"r_chat": {CreatedVia: "chat", OperatorID: "telegram:123"},
		"r_api":  {CreatedVia: "api", OperatorID: "telegram:123"},
	}}
}

func p(s string) *string { return &s }

var (
	admin   = Viewer{Names: true, Missions: true, UserID: "u_admin", Project: func(string) bool { return true }}
	member  = Viewer{UserID: "u_member", Project: func(id string) bool { return id == "p" }}
	project = Viewer{Project: func(id string) bool { return id == "p" }}
)

func task(source persistence.TaskCreationSource, origin, who, key string) *persistence.Task {
	t := &persistence.Task{ID: "t", ProjectID: "p", CreationSource: source, GoalOrigin: origin}
	if who != "" {
		t.CreatedByActor = p(who)
	}
	if key != "" {
		t.CreatedByAPIKeyID = p(key)
	}
	return t
}

func with(t *persistence.Task, set func(*persistence.Task)) *persistence.Task { set(t); return t }

func TestWhatEachTaskSays(t *testing.T) {
	const user = persistence.TaskCreationSourceUser
	turn := func(id string) func(*persistence.Task) {
		return func(k *persistence.Task) { k.ChatTurnID = p(id) }
	}
	reminder := func(id string) func(*persistence.Task) {
		return func(k *persistence.Task) {
			k.Payload = []byte(`{"context":{"scheduled_reminder_id":"` + id + `"}}`)
		}
	}
	for name, c := range map[string]struct {
		task          *persistence.Task
		admin, member string
	}{
		"console":            {task(user, "ui", "user:u_ada", ""), "Ada, through the console", "Another person, through the console"},
		"owned key":          {task(user, "rest", "api_key:akey_owned", "akey_owned"), "Ada, with key laptop (sk-ab…), through the API", "Key laptop (sk-ab…), through the API"},
		"rotated key":        {task(user, "rest", "api_key:akey_before", "akey_owned"), "Ada, with key laptop (sk-ab…), through the API", "Key laptop (sk-ab…), through the API"},
		"companion key":      {task("COMPANION", "companion", "api_key:akey_minted", "akey_minted"), "Key ci (sk-cd…), through a companion app", "Key ci (sk-cd…), through a companion app"},
		"key elsewhere":      {task("A2A", "a2a", "", "akey_other"), "Key secret-plan, through another agent (A2A)", "A key of another project, through another agent (A2A)"},
		"removed key":        {task(user, "rest", "", "akey_gone"), "A key that was removed, through the API", "A key that was removed, through the API"},
		"agent's key":        {task(user, "rest", "", "key_agent"), "Another task", "Another task"},
		"warm agent's key":   {task(user, "rest", "", "key_warm"), "Another task", "Another task"},
		"agent's gone key":   {task(user, "rest", "", "key_gone"), "Another task", "Another task"},
		"configured key":     {task(user, "rest", "system:operator_key:00", ""), "A key from the server's configuration, through the API", "A key from the server's configuration, through the API"},
		"sign-in off":        {task(user, "ui", "anonymous:x", ""), "The console", "The console"},
		"linked chat":        {with(task(user, "chat", "", ""), turn("c_tel")), "Tel, through a Telegram chat", "A Telegram chat"},
		"unlinked chat":      {with(task(user, "chat", "", ""), turn("c_unlinked")), "A Slack chat", "A Slack chat"},
		"email":              {with(task(user, "chat", "", ""), turn("c_mail")), "An email", "An email"},
		"chat record gone":   {with(task(user, "chat", "", ""), turn("c_gone")), "A chat", "A chat"},
		"webhook":            {task(user, "webhook", "system:webhook:gitlab", ""), "The webhook gitlab", "The webhook gitlab"},
		"GitHub issue":       {task(user, "github", "", ""), "A GitHub event", "A GitHub event"},
		"GitHub check":       {task(user, "github_ci", "", ""), "A GitHub check result", "A GitHub check result"},
		"reminder from chat": {with(task("SCHEDULED", "reminder", "", ""), reminder("r_chat")), "Tel, through a schedule", "A schedule"},
		"reminder typed":     {with(task("SCHEDULED", "reminder", "", ""), reminder("r_api")), "A schedule", "A schedule"},
		"broker schedule":    {task("SCHEDULED", "broker", "api_key:akey_owned", "akey_owned"), "Ada, with key laptop (sk-ab…), through a schedule", "Key laptop (sk-ab…), through a schedule"},
		"autonomy":           {task("AUTONOMOUS", "autonomy", "system:autonomy", ""), "Autonomy", "Autonomy"},
		"mission":            {task("AUTONOMOUS", "mission", "system:mission", ""), "A mission", "A mission"},
		"project check":      {task(user, "doctor", "", ""), "The project check", "The project check"},
		"replay":             {task("FORK", "fork", "system:counterfactual", ""), "A replay of another task", "A replay of another task"},
		"replay by origin":   {task("DELEGATION", "counterfactual", "", ""), "A replay of another task", "A replay of another task"},
		"old autonomy":       {task("AUTONOMOUS", "", "", ""), "Autonomy", "Autonomy"},
		"old and empty":      {task(user, "", "", ""), "Not recorded", "Not recorded"},
		"unreadable actor":   {task(user, "", "nonsense", ""), "Not recorded", "Not recorded"},
	} {
		_, r := fixture()
		if got := r.For(context.Background(), admin, c.task)["t"].Text; got != c.admin {
			t.Errorf("%s, administrator: %q, want %q", name, got, c.admin)
		}
		if got := r.For(context.Background(), member, c.task)["t"].Text; got != c.member {
			t.Errorf("%s, project user: %q, want %q", name, got, c.member)
		}
		if got := r.For(context.Background(), project, c.task)["t"].Text; got != c.member {
			t.Errorf("%s, project key: %q, want %q", name, got, c.member)
		}
	}
}

func TestEverySourceHasWords(t *testing.T) {
	// A new goal origin must not read as "Not recorded".
	for _, origin := range []string{"rest", "companion", "ui", "autonomy", "doctor", "broker", "reminder", "webhook", "github", "github_ci",
		"chat", "a2a", "mission", "checkpoint", "route", "delegation", "spawn_project", "call_project", "fork", "counterfactual"} {
		if !persistence.IsKnownGoalOrigin(origin) {
			t.Fatalf("%s is no longer an origin", origin)
		}
		_, r := fixture()
		if got := r.For(context.Background(), admin, task(persistence.TaskCreationSourceUser, origin, "", ""))["t"]; got.Source == "" {
			t.Errorf("a task whose goal came from %q names no source", origin)
		}
	}
}

// An erasure deletes user_identities and leaves users.display_name, so "no
// sign-in left" must hide the name as a disabled or deleted account does.
func TestRemovedPersonHasNoName(t *testing.T) {
	for _, id := range []string{"u_off", "u_erased", "u_never_there"} {
		_, r := fixture()
		k := task(persistence.TaskCreationSourceUser, "ui", "user:"+id, "")
		if got := r.For(context.Background(), admin, k)["t"].Person; got != "A removed person" {
			t.Errorf("%s: %q", id, got)
		}
		if got := r.For(context.Background(), member, k)["t"].Person; got != "Another person" {
			t.Errorf("%s: a project user learns %q", id, got)
		}
	}
}

func TestAFailedReadIsNotARemoval(t *testing.T) {
	s, r := fixture()
	s.usersErr, s.keyErr = errors.New("down"), errors.New("down")
	if got := r.For(context.Background(), admin, task("USER", "ui", "user:u_ada", ""))["t"]; got.Person != "A person" || got.Note != "The account could not be read." {
		t.Errorf("person: %+v", got)
	}
	if got := r.For(context.Background(), admin, task("USER", "rest", "", "akey_owned"))["t"]; got.Key != "a key" || got.Note != "The key could not be read." {
		t.Errorf("key: %+v", got)
	}
	// A daemon without any of the stores still answers.
	if got := (Resolver{}).For(context.Background(), admin, task("USER", "ui", "user:u_ada", ""))["t"].Person; got != "A person" {
		t.Errorf("no stores: %q", got)
	}
}

func TestYouAndNotes(t *testing.T) {
	_, r := fixture()
	ada := Viewer{UserID: "u_ada", Project: member.Project}
	if got := r.For(context.Background(), ada, task("USER", "rest", "", "akey_owned"))["t"].Text; got != "You, with key laptop (sk-ab…), through the API" {
		t.Errorf("my own key: %q", got)
	}
	k := task("COMPANION", "companion", "", "akey_minted")
	if got := r.For(context.Background(), admin, k)["t"]; got.Person != "" || got.Note != "Ada created this key. It has no owner." {
		t.Errorf("who minted a key is a note, not the person: %+v", got)
	}
	if got := r.For(context.Background(), member, k)["t"].Note; got != "" {
		t.Errorf("a project user reads the minter: %q", got)
	}
	if got := r.For(context.Background(), admin, task("USER", "ui", "user:u_ctl", ""))["t"].Person; got != "Eve[2J" {
		t.Errorf("control characters survive in a name: %q", got)
	}
	if got := r.For(context.Background(), admin, task("USER", "ui", "user:u_blank", ""))["t"]; got.Person != "A person" || got.Note == "" {
		t.Errorf("a nameless account: %+v", got)
	}
}

func TestATaskOfATask(t *testing.T) {
	s, r := fixture()
	s.tasks["root"] = &persistence.Task{ID: "root", ProjectID: "p", CreationSource: "USER", GoalOrigin: "rest", CreatedByAPIKeyID: p("akey_owned")}
	s.tasks["mid"] = &persistence.Task{ID: "mid", ProjectID: "p", CreationSource: "ROUTE", GoalOrigin: "route", ParentTaskID: p("root")}
	child := func(id, parent string) *persistence.Task {
		return &persistence.Task{ID: id, ProjectID: "p", CreationSource: "DELEGATION", GoalOrigin: "delegation",
			ParentTaskID: p(parent), CreatedByActor: p("api_key:akey_before_rotation")}
	}
	got := r.For(context.Background(), admin, child("a", "mid"), child("b", "mid"), child("c", "gone"))
	for _, id := range []string{"a", "b"} {
		if got[id].Person != "Ada" || got[id].Source != "another task" || got[id].TaskID != "mid" {
			t.Errorf("%s: %+v", id, got[id])
		}
	}
	if s.taskReads != 3 || s.userReads != 1 {
		t.Errorf("%d task reads and %d account reads for 3 rows, want 3 (mid, root, gone) and 1", s.taskReads, s.userReads)
	}
	if got["c"].Text != "A key that was removed, through another task" {
		t.Errorf("a child whose parent is gone keeps what it recorded: %+v", got["c"])
	}
	// A line that loops ends.
	s.tasks["x"], s.tasks["y"] = child("x", "y"), child("y", "x")
	if got := r.For(context.Background(), admin, s.tasks["x"])["x"]; got.Source != "another task" {
		t.Errorf("a loop: %+v", got)
	}
}

func TestACallFromAnotherProject(t *testing.T) {
	s, r := fixture()
	s.tasks["caller"] = &persistence.Task{ID: "caller", ProjectID: "q", CreatedByActor: p("user:u_ada")}
	k := &persistence.Task{ID: "t", ProjectID: "p", CreationSource: "DELEGATION", GoalOrigin: "call_project",
		ParentTaskID: p("caller"), CreatedByActor: p("system:cross_project_call"), CreatedByAPIKeyID: p("akey_owned")}
	if got := r.For(context.Background(), admin, k)["t"]; got.Text != "A task of the project q" || got.TaskID != "caller" || got.Person != "" {
		t.Errorf("administrator: %+v", got)
	}
	if got := r.For(context.Background(), member, k)["t"]; got.Text != "Another project" || got.TaskID != "" {
		t.Errorf("a project user learns about a project they may not open: %+v", got)
	}
}

// No link names a task of a project the reader may not open, whatever the row
// claims about its parent.
func TestAForeignParentIsNotLinked(t *testing.T) {
	s, r := fixture()
	s.tasks["foreign"] = &persistence.Task{ID: "foreign", ProjectID: "q", CreatedByActor: p("user:u_member")}
	for _, k := range []*persistence.Task{
		{ID: "t", ProjectID: "p", CreationSource: "DELEGATION", GoalOrigin: "delegation", ParentTaskID: p("foreign")},
		{ID: "t", ProjectID: "p", CreationSource: "FORK", GoalOrigin: "fork", ParentTaskID: p("foreign"), CreatedByActor: p("system:counterfactual")},
	} {
		if got := r.For(context.Background(), member, k)["t"]; got.TaskID != "" || got.Person != "" {
			t.Errorf("%s: %+v", k.GoalOrigin, got)
		}
	}
}

func TestMissionLink(t *testing.T) {
	_, r := fixture()
	k := task("AUTONOMOUS", "mission", "system:mission", "")
	k.MissionID = p("m1")
	if got := r.For(context.Background(), admin, k)["t"].MissionID; got != "m1" {
		t.Errorf("administrator: %q", got)
	}
	if got := r.For(context.Background(), member, k)["t"].MissionID; got != "" {
		t.Errorf("project user: %q", got)
	}
}

func TestAListWithoutPeopleReadsNoAccounts(t *testing.T) {
	s, r := fixture()
	r.For(context.Background(), admin, task("AUTONOMOUS", "autonomy", "system:autonomy", ""))
	if s.userReads != 0 {
		t.Errorf("%d account reads", s.userReads)
	}
}

func TestWarmKeyPrefixIsTheMinters(t *testing.T) {
	if warmKeyNamePrefix != taskkeys.WarmAgentKeyNamePrefix {
		t.Errorf("%q and %q differ", warmKeyNamePrefix, taskkeys.WarmAgentKeyNamePrefix)
	}
}
