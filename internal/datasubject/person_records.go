package datasubject

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"vornik.io/vornik/internal/persistence"
)

// The records nobody links to a subject by hand (GitHub #1397): what the
// person's accounts, keys and chat identities own or started. An erasure
// deletes the rows that are only theirs, and masks them in the records of work
// they started, which stay because other people work with them.
//
// see LLD § https://docs.vornik.io §15.22

// PersonScope is what stored records say belongs to the person. Read before
// the erasure deletes the sign-ins it is read from.
type PersonScope struct {
	Accounts []string // users.id
	Keys     []string // api_keys.id
	Speakers []string // "<channel>:<id at the channel>"
	// KeyHashes is the start of each key's hash, as api_key_sha256: names it.
	KeyHashes []string
	// Handles is their recorded names without a channel. A Telegram message
	// holds the sender's username.
	Handles  []string
	WebChats []string // web chats recorded as theirs, by the part of the row id after "webchat/"
	Turns    []string // chat_audit_log.id of their own chat turns
	Tasks    []string // tasks they started, with the tasks those started
	Missions []string // missions they started or wrote to
	Projects []string // where they chatted: bounds the search for tool checks
	Prompts  []string // chat_system_prompts.hash of their chat turns
	// Reminders counts their reminders, for the plan.
	Reminders int
	// CutOff is the starts of earlier runs that left no report (AuditEraseStarted).
	CutOff []string
}

// AuditEraseStarted is the admin_audit action of an erasure that begins.
const AuditEraseStarted = "subject.erase-start"

// UnlinkedScope is the part of a PersonScope that only rows the erasure deletes
// tie to the person. A run records it first, for a run after one that was cut off.
type UnlinkedScope struct {
	Tasks    []string `json:"tasks,omitempty"`
	Missions []string `json:"missions,omitempty"`
	Projects []string `json:"projects,omitempty"`
	Prompts  []string `json:"prompts,omitempty"`
}

// Empty reports that nothing belongs to the person.
func (s PersonScope) Empty() bool {
	return len(s.Accounts)+len(s.Keys)+len(s.Tasks)+len(s.Missions)+s.Reminders == 0
}

// Authors is every form in which a server-written author of a task message
// names the person, except a bare username (Handles). The history of the forms:
// see LLD § https://docs.vornik.io §15.26
func (s PersonScope) Authors() []string {
	out := slices.Clone(s.Speakers) // slack:<id>
	add := func(prefix string, ids []string) {
		for _, id := range ids {
			out = append(out, prefix+id)
		}
	}
	add("session:", s.Accounts)
	add("console:", s.Accounts)
	add("api_key_id:", s.Keys)
	add("api_key_sha256:", s.KeyHashes)
	for _, sp := range s.Speakers {
		if n, ok := strings.CutPrefix(sp, "telegram:"); ok {
			out = append(out, "tg:"+n)
		}
	}
	return out
}

// TurnSpeakers is every form in which chat_audit_log.user_id names the person. The
// channel is part of the value: the same id on two channels is two people. The forms:
// see LLD § https://docs.vornik.io §15.28
func (s PersonScope) TurnSpeakers() []string {
	out := slices.Clone(s.Speakers)
	for _, id := range s.Accounts {
		out = append(out, "user:"+id)
	}
	for _, id := range s.Keys {
		out = append(out, "api_key:"+id)
	}
	return out
}

// UnattributedTurns says which chats no report can give to a person: noWriter
// messages have no known writer, modelCalls no known caller. The last sentence
// holds always.
func UnattributedTurns(noWriter, modelCalls int) []string {
	var out []string
	if noWriter > 0 {
		out = append(out, fmt.Sprintf("%d chat message(s) of this installation are stored without a known writer: written in the browser without sign-in, "+
			"or before the software recorded the writer. The software cannot tell whether any of them is this person's, so this report does not list them and an erasure does not change them.", noWriter))
	}
	if modelCalls > 0 {
		out = append(out, fmt.Sprintf("%d call(s) to the model endpoint of this installation are stored without their caller. This report does not list them. "+
			"An erasure masks this person only in the calls of missions that they started or wrote to.", modelCalls))
	}
	return append(out, "Chats are found by the accounts, keys and chat identities recorded for this person. A chat identity that nobody recorded for them is not searched. "+
		"A group conversation is not found when their last message in it is older than the period for which chat messages are kept.")
}

// LimitationRunCopies is said when an erasure meets messages the person wrote in
// tasks: only their own tasks are searched for copies.
const LimitationRunCopies = "A message this person wrote in another person's task can also be in the prompts and results of that task's runs. " +
	"Those copies are not changed; they go when the task is deleted."

// UnattributedMessages says which messages of people in tasks no report can
// give to a person: noAuthor have none, or a key that belongs to nobody; nameOnly
// have a name that is not recorded for this person.
func UnattributedMessages(noAuthor, nameOnly int) []string {
	const kept = " The software cannot tell whether any of them is this person's, so this report does not list them and an erasure does not change them."
	var out []string
	if noAuthor > 0 {
		out = append(out, fmt.Sprintf("%d message(s) that people wrote in tasks of this installation are stored without a known author: written without sign-in, or with a key from the configuration file.", noAuthor)+kept)
	}
	if nameOnly > 0 {
		out = append(out, fmt.Sprintf("%d message(s) that people wrote in tasks of this installation name their author only by a username that is not recorded for this person, "+
			"as messages from Telegram do.", nameOnly)+kept+" The operator can record a username of this person and repeat the request.")
	}
	return out
}

// MaskFunc masks the person in one stored text. ok is false when it could not
// be done safely; the text then stays as it was.
type MaskFunc func(text string, isJSON bool) (masked string, ok bool)

// MaskedRecord is what masking one task or mission, with its texts, did.
type MaskedRecord struct {
	// Busy: the task runs or the mission is active, so nothing was changed.
	Busy bool
	// Rows counts the changed rows by table.
	Rows map[string]int
	// Kept names the tables with a text that could not be masked.
	Kept []string
	// PromptsInUse are system prompts left for a turn whose task runs: the hash
	// of each, with the task.
	PromptsInUse map[string]string
}

// PersonRecords is the store of these records.
type PersonRecords interface {
	PersonScope(ctx context.Context, subjectID string) (PersonScope, error)
	// DeletePersonRows deletes the rows that are only the person's and replaces
	// the label of their keys. closed lists the accounts without a sign-in left:
	// only their sessions, codes and groups go. It counts by table.
	DeletePersonRows(ctx context.Context, s PersonScope, closed []string, ids []string) (map[string]int, error)
	MaskTask(ctx context.Context, taskID string, mask MaskFunc) (MaskedRecord, error)
	MaskMission(ctx context.Context, missionID string, mask MaskFunc) (MaskedRecord, error)
	// MaskNamed masks the person in the texts of rows that say nothing about whose
	// they are, wherever they name them.
	MaskNamed(ctx context.Context, mask MaskFunc) (MaskedRecord, error)
	// MaskChatCopies masks the tool checks of the person's direct chats and the
	// system prompts of their chat turns.
	MaskChatCopies(ctx context.Context, s PersonScope, mask MaskFunc) (MaskedRecord, error)
	// RunRowsLeft counts, by table, the rows with text whose run was deleted
	// before: no path leads from a person to them (GitHub #1450).
	RunRowsLeft(ctx context.Context) (map[string]int, error)
}

// AccessRemover takes an account's access away: the function behind "remove
// access" on the users page.
type AccessRemover interface {
	RemoveUserAccess(ctx context.Context, userID string) error
}

// TableMissions is not linkable: a mission is found by who started it.
const TableMissions LinkableTable = "missions"

// TableIntentVerdicts names, in a failure, the tool checks of a project: the row
// id is the project's.
const TableIntentVerdicts LinkableTable = "intent_verdicts"

// PersonRowsOutcome counts, for one table, the rows an erasure deleted or
// masked without a link.
type PersonRowsOutcome struct {
	Table   string `json:"table"`
	Deleted int    `json:"deleted,omitempty"`
	Masked  int    `json:"masked,omitempty"`
}

const (
	reasonMissionActive = "this mission is active and works from its charter and its messages, so nothing in it was " +
		"changed: stop it, or edit the charter first and pause it, then run the erasure again"
	reasonLastAdmin = "this is the only administrator account, so its access and its rows were kept: make " +
		"another account an administrator, then run the erasure again"
	reasonTextKept = "a stored text could not be masked safely (it is not valid JSON, or two of its keys would " +
		"become the same); it has NOT been changed"
)

// erasePersonRecords runs after the planned actions.
func (e *Executor) erasePersonRecords(ctx context.Context, s PersonScope, ids []string, idErr error, res *ErasureResult) {
	fail := func(t LinkableTable, id string, err error) {
		res.Failed = append(res.Failed, FailedAction{Table: t, RowID: id, Err: err.Error()})
	}
	closed := e.closeAccounts(ctx, res)
	deleted, err := e.Person.DeletePersonRows(ctx, s, closed, liveIdentifiers(ids))
	if err != nil {
		fail("person_records", "*", err)
	}
	masked := map[string]int{}
	defer func() { res.PersonRows = personRows(deleted, masked) }()
	if idErr == nil && len(liveIdentifiers(ids)) == 0 {
		idErr = errors.New("the subject has no usable identifiers recorded")
	}
	res.NotSearched = len(ids) - len(liveIdentifiers(ids))
	mask := res.workMasker(ids, false)
	record := func(table LinkableTable, id string, r MaskedRecord, err error, busy string) {
		if err != nil {
			fail(table, id, err)
			return
		}
		for t, n := range r.Rows {
			masked[t] += n
		}
		a := DeferredAction{Table: table, RowID: id, Disposition: DispositionRedact, Reason: busy}
		if r.Busy {
			if table == TableTasks {
				a.LiveTaskID = id
			}
			res.Deferred = append(res.Deferred, a)
		}
		if len(r.Kept) > 0 {
			sort.Strings(r.Kept)
			a.Reason = reasonTextKept + " (" + strings.Join(r.Kept, ", ") + ")"
			res.Deferred = append(res.Deferred, a)
		}
	}
	if idErr == nil {
		r, err := e.Person.MaskNamed(ctx, res.workMasker(ids, true))
		record("person_records", "*", r, err, "")
	}
	e.deferRunRowsLeft(ctx, res)
	if s.Empty() && len(s.Prompts) == 0 {
		return
	}
	// The copies of a chat are handled without an identifier too: a prompt goes
	// with its turn, and there is nothing to search the rest by.
	if idErr != nil {
		res.deferWork(s, idErr)
		s.Missions, s.Tasks = nil, nil
	}
	for _, id := range s.Missions {
		r, err := e.Person.MaskMission(ctx, id, mask)
		record(TableMissions, id, r, err, reasonMissionActive)
	}
	for _, id := range s.Tasks {
		r, err := e.Person.MaskTask(ctx, id, mask)
		record(TableTasks, id, r, err, fmt.Sprintf("task %s, which this person started, has not ended, so its records were "+
			"left untouched; run the erasure again once it has", id))
	}
	r, err := e.Person.MaskChatCopies(ctx, s, mask)
	if err != nil {
		// By name, so that the next run finds them: their turns are deleted.
		for _, project := range s.Projects {
			fail(TableIntentVerdicts, project, err)
		}
		for _, hash := range s.Prompts {
			fail(TableChatSystemPrompts, hash, err)
		}
		return
	}
	record(TableChatSystemPrompts, "*", r, nil, "")
	for _, hash := range slices.Sorted(maps.Keys(r.PromptsInUse)) {
		e.recordReferrers(Action{Disposition: DispositionRedact},
			TurnResult{DeferredReferrers: []ReferrerDeferral{{RowID: hash, LiveTaskID: r.PromptsInUse[hash], Arrived: r.PromptsInUse[hash] == ""}}}, res)
	}
}

// closeAccounts removes the access of the person's accounts and returns those
// whose access is gone.
func (e *Executor) closeAccounts(ctx context.Context, res *ErasureResult) []string {
	var closed []string
	for _, a := range res.AccountNames {
		if !a.Replaced {
			continue
		}
		err := errors.New("this executor cannot remove an account's access")
		if e.Access != nil {
			err = e.Access.RemoveUserAccess(ctx, a.AccountID)
		}
		switch {
		case errors.Is(err, persistence.ErrLastAdmin):
			res.Deferred = append(res.Deferred, DeferredAction{Table: TableUsers, RowID: a.AccountID,
				Disposition: DispositionDelete, Reason: reasonLastAdmin})
		case err != nil:
			res.Failed = append(res.Failed, FailedAction{Table: TableUsers, RowID: a.AccountID,
				Err: fmt.Sprintf("remove the account's access: %v", err)})
		default:
			closed = append(closed, a.AccountID)
		}
	}
	return closed
}

// deferRunRowsLeft keeps the request open while texts of deleted runs are
// stored: the person can be named there and nothing says so.
func (e *Executor) deferRunRowsLeft(ctx context.Context, res *ErasureResult) {
	left, err := e.Person.RunRowsLeft(ctx)
	if err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: "person_records", RowID: "*", Err: err.Error()})
		return
	}
	for _, table := range slices.Sorted(maps.Keys(left)) {
		if left[table] == 0 {
			continue
		}
		res.Deferred = append(res.Deferred, DeferredAction{Table: LinkableTable(table), RowID: "*", Disposition: DispositionRedact,
			Reason: fmt.Sprintf("%d rows belong to runs that were deleted before. Nothing leads from this person to them any more, so "+
				"they were not searched and have NOT been changed. The next retention sweep removes their texts; run the erasure "+
				"again after it. If automatic retention is off, `vornikctl retention --apply` does it", left[table])})
	}
}

func personRows(deleted, masked map[string]int) []PersonRowsOutcome {
	by := map[string]PersonRowsOutcome{}
	for t, n := range deleted {
		by[t] = PersonRowsOutcome{Table: t, Deleted: n}
	}
	if o, ok := by["api_keys"]; ok { // the row stays: its label was replaced
		by["api_keys"] = PersonRowsOutcome{Table: o.Table, Masked: o.Deleted}
	}
	for t, n := range masked {
		o := by[t]
		o.Table, o.Masked = t, n
		by[t] = o
	}
	var out []PersonRowsOutcome
	for _, o := range by {
		if o.Deleted+o.Masked > 0 {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}

// maskWork masks one text of a record of work. A string that still names the
// person after masking, in another spelling or encoding, goes whole: unlike
// another person's message it is a log, and a rest that can never be masked
// would keep the request open for ever.
//
// unlinked: nothing but the text says that it is about the person, so a name of
// one word counts only where it is written with a capital.
func maskWork(text string, isJSON bool, ids []string, unlinked bool) (string, bool) {
	ids = liveIdentifiers(ids)
	names := func(s string) bool {
		variants := textVariants(s)
		for _, id := range ids {
			if namesWhole(id, variants) && (!unlinked || !onlyAsWord(s, id)) {
				return true
			}
		}
		return false
	}
	// Letters escaped in a JSON string inside the text hide a name.
	if strings.TrimSpace(text) == "" || !names(text) && !strings.Contains(text, `\u`) {
		return text, true
	}
	var one func(s string) string
	one = func(s string) string {
		if holdsJSON(s) {
			if m, err := maskWorkJSON(s, ids, one); err == nil {
				return m
			}
		}
		if s == "" || !names(s) {
			return s
		}
		if m := maskText(s, ids); !names(m) {
			return m
		}
		return maskToken
	}
	if !isJSON {
		return one(text), true
	}
	m, err := maskWorkJSON(text, ids, one)
	if err != nil {
		return text, false
	}
	return m, true
}

// workMasker is maskWork for ids, and counts the texts that still hold one of
// them inside a longer word or in small letters.
func (r *ErasureResult) workMasker(ids []string, unlinked bool) MaskFunc {
	live := liveIdentifiers(ids)
	return func(text string, isJSON bool) (string, bool) {
		m, ok := maskWork(text, isJSON, live, unlinked)
		if ok && holdsLongerForm(m, live) {
			r.LongerForms++
		}
		if ok && unlinked && slices.ContainsFunc(live, func(id string) bool { return onlyAsWord(m, id) }) {
			r.SmallLetters++
		}
		return m, ok
	}
}

// holdsLongerForm reports that an identifier of at least four characters stands
// at the start of a longer word of s: "Novákovi", "Nováková".
func holdsLongerForm(s string, ids []string) bool {
	text := normaliseForRedaction(s)
	for _, id := range ids {
		needle := normaliseForRedaction(id)
		if utf8.RuneCountInString(alnumOnly(needle)) < minAlnumIdentifierLen {
			continue
		}
		for i := 0; ; {
			j := strings.Index(text[i:], needle)
			if j < 0 {
				break
			}
			before, _ := utf8.DecodeLastRuneInString(text[:i+j])
			i += j + len(needle)
			after, _ := utf8.DecodeRuneInString(text[i:])
			if !isWordRune(before) && unicode.IsLetter(after) {
				return true
			}
		}
	}
	return false
}

// onlyAsWord reports that id is one word and stands in s in small letters only:
// "will" in a text about nobody.
func onlyAsWord(s, id string) bool {
	id = strings.TrimSpace(id)
	if strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return false
	}
	found := false
	for _, m := range regexp.MustCompile(`(?i)`+regexp.QuoteMeta(id)).FindAllStringIndex(s, -1) {
		if !onWordBoundary(s, m[0], m[1]) {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(s[m[0]:]); !unicode.IsLower(r) {
			return false
		}
		found = true
	}
	return found
}

// maskWorkJSON masks each string of a JSON value, and each number that is an
// identifier (a chat id), which becomes 0.
func maskWorkJSON(text string, ids []string, one func(string) string) (string, error) {
	doc, err := decodeJSON([]byte(text))
	if err != nil {
		return "", err
	}
	changed := false
	doc = walkNumbers(doc, func(n json.Number) json.Number {
		for _, id := range ids {
			if strings.TrimPrefix(n.String(), "-") == strings.TrimPrefix(strings.TrimSpace(id), "-") {
				changed = true
				return "0"
			}
		}
		return n
	})
	doc, err = walkJSONKeysChecked(doc, func(s string) string {
		m := one(s)
		changed = changed || m != s
		return m
	})
	if err != nil || !changed {
		return text, err
	}
	out, err := json.Marshal(doc)
	return string(out), err
}

func walkNumbers(v any, f func(json.Number) json.Number) any {
	switch t := v.(type) {
	case json.Number:
		return f(t)
	case []any:
		for i := range t {
			t[i] = walkNumbers(t[i], f)
		}
	case map[string]any:
		for k := range t {
			t[k] = walkNumbers(t[k], f)
		}
	}
	return v
}

// deferWork records each mission and task by its id, so that a later run finds
// them by this report (PersonScope).
func (r *ErasureResult) deferWork(s PersonScope, cause error) {
	reason := fmt.Sprintf("nothing to mask by (%v), so this record of the person's work has NOT been changed", cause)
	for _, id := range s.Missions {
		r.Deferred = append(r.Deferred, DeferredAction{Table: TableMissions, RowID: id, Disposition: DispositionRedact, Reason: reason})
	}
	for _, id := range s.Tasks {
		r.Deferred = append(r.Deferred, DeferredAction{Table: TableTasks, RowID: id, Disposition: DispositionRedact, Reason: reason})
	}
}

// personRowKinds says in plain words what the rows of a table are.
var personRowKinds = map[string]string{
	"ui_sessions":             "your sign-in sessions in the browser",
	"link_codes":              "codes made to link your chat accounts",
	"key_claim_attempts":      "your attempts to claim an API key",
	"operator_identity_link":  "the links between your chat accounts and your account",
	"dispatcher_reminders":    "your reminders",
	"groups":                  "the access group that was yours alone",
	"group_members":           "your memberships in access groups",
	"api_keys":                "the labels of your API keys",
	"llm_response_cache":      "stored model answers that named you",
	"mission_chats":           "chats you connected to a mission",
	"mission_chat_replies":    "the notes of which chat a mission answers",
	"mission_chat_messages":   "the notes of what a mission asked in your chat",
	"task_chat_messages":      "the notes of which message in your chat a task sent",
	"task_watchers":           "your chat's place on a task's list of chats to tell",
	"profile_use_audit":       "the log of when your profile was used",
	"tasks":                   "instructions and results of tasks you started",
	"executions":              "results and saved states of the runs of your tasks",
	"execution_live_events":   "the event log of the runs of your tasks",
	"execution_step_outcomes": "step results of your tasks",
	"task_outside_texts":      "outside texts that your tasks read",
	"step_prompts":            "prompts sent to a model for your tasks",
	"intent_verdicts":         "safety checks of tool calls made for you",
	"chat_system_prompts":     "system prompts used in your chats and missions",
	"chat_audit_log":          "model calls of your missions",
	"missions":                "missions you started or wrote to",
	"mission_messages":        "messages of those missions",
	"mission_events":          "events of those missions",
	"mission_reports":         "reports of those missions",
	"mission_sources":         "the sources those missions read from",

	// GitHub #1430.
	"execution_hints":                  "hints given to the runs of your tasks",
	"execution_narration":              "progress notes of your tasks",
	"execution_ratings":                "reasons written about the results of your tasks",
	"execution_quality_scores":         "quality checks of your tasks",
	"llm_exchanges":                    "recorded model calls of your tasks",
	"task_judge_verdicts":              "judgements of the results of your tasks",
	"task_post_mortems":                "reports on why your tasks failed",
	"task_scratchpad":                  "working notes of your tasks",
	"task_scratchpads":                 "working notes of your tasks",
	"telegram_task_threads":            "titles of the chat threads of your tasks",
	"cross_project_calls":              "requests that your tasks sent to other projects, with the answers",
	"project_spawns":                   "settings of projects that your tasks created",
	"chat_memory_write_confirmations":  "open questions whether to save your note for everyone",
	"project_wizard_sessions":          "conversations about setting up a project",
	"fixit_sessions":                   "conversations about repairing a failure",
	"installation_onboarding_sessions": "conversations about setting up the installation",
	"companion_oauth_codes":            "sign-in codes of assistants you connected",
	"companion_oauth_device_codes":     "sign-in codes of devices you connected",
	"companion_oauth_tokens":           "sign-ins of assistants you connected",
	"mcp_oauth_tokens":                 "stored sign-ins of your own accounts at outside services (the access you gave there ends only when you withdraw it there)",
	"agent_integration_approvals":      "approved connections of your own accounts at outside services",
	"project_memory_quarantine":        "texts held back from memory that name you",
	"memory_quarantine":                "texts held back from memory that name you", // its name on SQLite, which exports and does not erase
	"approver_devices":                 "labels of paired devices that name you",
	"approver_pairings":                "labels of paired devices that name you",
	"project_skills":                   "the stated author of a skill, where it is you",
}

// maskedByText are the tables where a row says nothing about whose it is, so the
// person is masked wherever a text names them (GitHub #1430).
var maskedByText = map[string]bool{"project_wizard_sessions": true, "fixit_sessions": true, "installation_onboarding_sessions": true,
	"project_memory_quarantine": true, "approver_devices": true, "approver_pairings": true, "project_skills": true}

// The subject-facing sentences.
const (
	narrativePersonRowsDeleted = "%d record(s) that were only yours were deleted."
	narrativePersonRowsMasked  = "You were masked in %d record(s) of work you started. The records stay, because they are " +
		"shared work. Your known identifiers were removed from them; the other words were not changed."
	narrativeNamedRowsMasked = "You were masked in %d record(s) that named you. The records stay. Your known identifiers were " +
		"removed from them; the other words were not changed."
	narrativeKeyLabels = "The label of %d key(s) was replaced by a neutral text. The number of a key stays, because " +
		"records of past work refer to it."
)

func (r *ErasureResult) personRowEntries() []NarrativeEntry {
	var out []NarrativeEntry
	for _, o := range r.PersonRows {
		what := personRowKinds[o.Table]
		if what == "" {
			what = "records of work you started (" + o.Table + ")"
		}
		add := func(format string, n int) {
			if n > 0 {
				out = append(out, NarrativeEntry{Table: LinkableTable(o.Table), RowID: "*", What: what, Outcome: fmt.Sprintf(format, n)})
			}
		}
		add(narrativePersonRowsDeleted, o.Deleted)
		if o.Table == "api_keys" {
			add(narrativeKeyLabels, o.Masked)
			continue
		}
		if maskedByText[o.Table] {
			add(narrativeNamedRowsMasked, o.Masked)
			continue
		}
		add(narrativePersonRowsMasked, o.Masked)
	}
	return out
}

// ErasedKeyName replaces api_keys.name.
const ErasedKeyName = "Erased key"
