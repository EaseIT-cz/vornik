package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
)

// Missions CLI (GitHub #1230; LLD 2026-12-23-missions-design.md, 10.8).

var (
	missionProject     string
	missionJSONOut     bool
	missionCharterFile string
	missionModel       string
	missionDailyTokens int64
	missionReports     string
	missionNeedsYou    string
	missionJobResults  string
	missionStatusTold  string
	missionMessages    int
)

// missionRow and missionDetail are the fields the CLI prints of the API's
// MissionJSON and MissionDetailJSON.
type missionRow struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	Charter         string     `json:"charter"`
	Model           string     `json:"model"`
	Status          string     `json:"status"`
	Turn            int64      `json:"turn"`
	Running         bool       `json:"running"`
	NextWakeAt      *time.Time `json:"nextWakeAt"`
	NotBefore       *time.Time `json:"notBefore"`
	FailedTurns     int        `json:"failedTurns"`
	Notice          string     `json:"notice"`
	DailyTokenLimit int64      `json:"dailyTokenLimit"`
	Reports         string     `json:"reports"`
	Notify          struct {
		NeedsYou   bool `json:"needsYou"`
		JobResults bool `json:"jobResults"`
		Status     bool `json:"status"`
	} `json:"notify"`
	TasksCreated    int64 `json:"tasksCreated"`
	SummarizedTo    int64 `json:"summarizedTo"`
	SummaryFailures int   `json:"summaryFailures"`
}

type missionDetail struct {
	missionRow
	TokensToday   int64 `json:"tokensToday"`
	PendingEvents int   `json:"pendingEvents"`
	OpenTasks     []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"openTasks"`
	MessageCount int `json:"messageCount"`
	Messages     []struct {
		Seq       int64           `json:"seq"`
		Turn      int64           `json:"turn"`
		Kind      string          `json:"kind"`
		Content   string          `json:"content"`
		ToolCalls json.RawMessage `json:"toolCalls"`
		CreatedAt time.Time       `json:"createdAt"`
	} `json:"messages"`
	OutsideSources []struct {
		Tool     string `json:"tool"`
		Ref      string `json:"ref"`
		Severity string `json:"severity"`
	} `json:"outsideSources"`
	ReportList []struct {
		Text      string    `json:"text"`
		Outside   bool      `json:"outside"`
		Delivery  string    `json:"delivery"`
		CreatedAt time.Time `json:"createdAt"`
	} `json:"reportList"`
	Unreached      bool   `json:"unreached"`
	Channel        string `json:"channel"`
	WriteDecisions []struct {
		TaskID    string    `json:"taskId"`
		Surface   string    `json:"surface"`
		Action    string    `json:"action"`
		Answer    string    `json:"answer"`
		Reason    string    `json:"reason"`
		Model     string    `json:"model"`
		CreatedAt time.Time `json:"createdAt"`
	} `json:"writeDecisions"`
}

var missionCmd = &cobra.Command{
	Use:   "mission",
	Short: "Start and steer missions: long work with a goal, done in many turns",
	Long: `A mission is a stored conversation that events wake up: a task it started
ended, a time it chose was reached, or you wrote to it. It works through tasks
of its project and asks you when it cannot go on. Only you end it.

Missions are off unless the daemon has missions.enabled: true. The commands
need an operator's key.

Stop every mission before you turn missions off, and wait until mission show
lists no open task. Turning them off ends neither a mission nor its tasks, and
the commands do not work while they are off.`,
}

func missionPath(parts ...string) string {
	p := "/api/v1/projects/" + url.PathEscape(missionProject) + "/missions"
	for _, part := range parts {
		p += "/" + url.PathEscape(part)
	}
	return p
}

var missionStartCmd = &cobra.Command{
	Use:   "start [charter]",
	Short: "Start a mission with a charter: its goal, limits and checkpoints",
	Long: `Start a mission. The charter says, in your words, what the mission is for,
what it must not do and when it has to ask you. At most 8,000 characters. Give
it as the argument, or as a file with --charter-file (- reads standard input).

Or begin with a ready-made one: mission starters lists them with their
questions. Name it with --from and answer with --set question=answer. --print
shows the finished charter and starts nothing, so you can edit it first.

Without --model the mission uses the model chat uses. When its model is not
available, no other model takes its place: the turn is tried again later, and
after 3 failures in a row the mission waits for you.

It sends you questions and what else needs you, and nothing more. --reports,
--job-results and --status-notices switch the other messages on. What is not
sent stands on the mission's page.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if missionStarterName != "" {
			return startFromStarter(cmd, args)
		}
		if len(missionAnswers) > 0 || missionStarterWorkflow != "" || missionPrint {
			return fmt.Errorf("--set, --workflow and --print go with --from")
		}
		charter, err := missionCharter(cmd.InOrStdin(), args)
		if err != nil {
			return err
		}
		return startMission(charter, missionDailyTokens, false)
	},
}

// missionNotify reads the switches that were given; the others stay out.
func missionNotify() (map[string]bool, error) {
	notify := map[string]bool{}
	for _, f := range []struct{ flag, value, name string }{
		{"needs-you", missionNeedsYou, "needsYou"}, {"job-results", missionJobResults, "jobResults"}, {"status-notices", missionStatusTold, "status"},
	} {
		switch f.value {
		case "":
		case "on", "off":
			notify[f.name] = f.value == "on"
		default:
			return nil, fmt.Errorf("--%s is on or off, not %q", f.flag, f.value)
		}
	}
	return notify, nil
}

// startMission starts one. reports: its instructions report news, which is only
// sent when the operator wants it.
func startMission(charter string, dailyTokens int64, reports bool) error {
	notify, err := missionNotify()
	if err != nil {
		return err
	}
	body := map[string]any{"charter": charter, "model": missionModel, "dailyTokens": dailyTokens}
	if missionReports != "" {
		body["reports"] = missionReports
	}
	if len(notify) > 0 {
		body["notify"] = notify
	}
	raw, err := postJSON(missionPath(), body)
	if err != nil || missionJSONOut {
		return printOr(raw, err)
	}
	var m missionRow
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	fmt.Printf("Mission %s started; its first turn runs within 10 seconds.\n", m.ID)
	if reports && m.Reports == "none" {
		fmt.Printf("Its reports are off: they stand only on its page. To get them: vornikctl mission edit -p %s %s --reports each\n", missionProject, m.ID)
	}
	return nil
}

func missionCharter(stdin io.Reader, args []string) (string, error) {
	if (len(args) == 1) == (missionCharterFile != "") {
		return "", fmt.Errorf("give the charter either as the argument or with --charter-file")
	}
	if len(args) == 1 {
		return args[0], nil
	}
	if missionCharterFile == "-" {
		raw, err := io.ReadAll(stdin)
		return string(raw), err
	}
	raw, err := os.ReadFile(missionCharterFile)
	return string(raw), err
}

var missionListCmd = &cobra.Command{
	Use:   "list",
	Short: "List a project's missions",
	Args:  cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		raw, err := fetchJSON(missionPath())
		if err != nil || missionJSONOut {
			return printOr(raw, err)
		}
		var body struct {
			Missions []missionRow `json:"missions"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return err
		}
		if len(body.Missions) == 0 {
			fmt.Println("No missions in this project.")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tTURN\tTASKS\tMODEL\tCHARTER")
		for _, m := range body.Missions {
			status := m.Status
			if m.state().Kind == persistence.MissionStateFailing {
				status += ", held up"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n", m.ID, status, m.Turn, m.TasksCreated, missionModelName(m.Model),
				textutil.TruncateRunes(strings.ReplaceAll(m.Charter, "\n", " "), 60))
		}
		return tw.Flush()
	},
}

func missionModelName(model string) string {
	if model == "" {
		return "(chat model)"
	}
	return model
}

var missionShowCmd = &cobra.Command{
	Use:   "show <mission-id>",
	Short: "Show a mission: what it waits for, its open tasks, use today, last messages",
	Args:  cobra.ExactArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		raw, err := fetchJSON(missionPath(args[0]))
		if err != nil || missionJSONOut {
			return printOr(raw, err)
		}
		var d missionDetail
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		printMission(os.Stdout, d, missionMessages)
		return nil
	},
}

var missionReportsText = map[string]string{
	"each": "each sent to your channel at once", "daily": "sent to your channel once a day", "none": "none sent to your channel"}

func printMission(w io.Writer, d missionDetail, messages int) {
	line := func(name, format string, args ...any) {
		_, _ = fmt.Fprintf(w, "%-14s %s\n", name+":", fmt.Sprintf(format, args...))
	}
	line("Mission", "%s in project %s", d.ID, d.ProjectID)
	line("Status", "%s", missionStatusText(d))
	line("Model", "%s", missionModelName(d.Model))
	line("Turns", "%d", d.Turn)
	line("Tokens today", "%d of %d", d.TokensToday, d.DailyTokenLimit)
	line("Tasks", "%d created, %d open", d.TasksCreated, len(d.OpenTasks))
	for _, t := range d.OpenTasks {
		_, _ = fmt.Fprintf(w, "  %s  %s\n", t.ID, t.Status)
	}
	if d.SummarizedTo > 0 {
		line("Summary", "stands for messages 1 to %d in the model's context", d.SummarizedTo)
	}
	if d.SummaryFailures > 0 {
		line("Summary", "the last %d attempts to write a new one failed; the third asks you", d.SummaryFailures)
	}
	if d.PendingEvents > 0 {
		line("Inbox", "%d events not yet seen by the mission", d.PendingEvents)
	}
	if d.Notice != "" {
		line("Last notice", "%s", d.Notice)
	}
	if d.Reports != "" {
		line("Tells you", "%s", missionTells(d))
		how := missionReportsText[d.Reports]
		if d.Unreached { // GitHub #1361
			how = "they stand here and in the console; no channel brings them to you"
		}
		line("Reports", "%s; the newest %d:", how, min(5, len(d.ReportList)))
	}
	for _, r := range d.ReportList[:min(5, len(d.ReportList))] {
		note := ""
		if r.Outside {
			note = " (may repeat text from an outside source)"
		}
		_, _ = fmt.Fprintf(w, "  %s%s\n    %s\n", r.CreatedAt.Local().Format(time.DateTime+" MST"), note, strings.ReplaceAll(r.Text, "\n", "\n    "))
	}
	if len(d.OutsideSources) > 0 {
		line("Outside text", "%d sources read; they count for every task it creates (vornikctl mission untaint)", len(d.OutsideSources))
		for _, s := range d.OutsideSources {
			_, _ = fmt.Fprintf(w, "  %-8s %s  %s\n", s.Severity, s.Tool, s.Ref)
		}
	}
	if len(d.WriteDecisions) > 0 {
		line("Write judge", "the last %d decisions, newest first", len(d.WriteDecisions))
		for _, j := range d.WriteDecisions {
			answer := j.Answer
			if answer == "" {
				answer = "no answer"
			}
			_, _ = fmt.Fprintf(w, "  %s  %s  %s  %s  by %s\n    action: %s\n    reason: %s\n", j.CreatedAt.Local().Format(time.DateTime+" MST"), answer, j.Surface, j.TaskID, j.Model,
				textutil.TruncateRunes(strings.Join(strings.Fields(j.Action), " "), 160), j.Reason)
		}
	}
	_, _ = fmt.Fprintf(w, "\nCharter:\n%s\n", d.Charter)
	if from := max(0, len(d.Messages)-messages); messages > 0 && len(d.Messages) > 0 {
		_, _ = fmt.Fprintf(w, "\nLast messages (%d of %d):\n", len(d.Messages)-from, d.MessageCount)
		for _, m := range d.Messages[from:] {
			text := m.Content
			if len(m.ToolCalls) > 0 {
				text = strings.TrimSpace(text + "\n" + string(m.ToolCalls))
			}
			_, _ = fmt.Fprintf(w, "[%d] %s, turn %d, %s\n%s\n", m.Seq, m.Kind, m.Turn, m.CreatedAt.Local().Format(time.DateTime+" MST"), textutil.TruncateRunes(text, 1000))
		}
	}
}

// missionTells names the switches for its messages.
func missionTells(d missionDetail) string {
	word := func(name string, on bool) string {
		if on {
			return name + " on"
		}
		return name + " off"
	}
	text := strings.Join([]string{word("needs you", d.Notify.NeedsYou), word("reports", d.Reports != "none"),
		word("job results", d.Notify.JobResults), word("status", d.Notify.Status)}, ", ")
	if d.Channel != "" && !d.Unreached {
		text += "; by " + d.Channel
	}
	if !d.Notify.NeedsYou {
		text += "; its questions stand only here and in the console"
	}
	return text
}

// state is the reading that the console and the chats show too.
func (r missionRow) state() persistence.MissionState {
	now := time.Now()
	m := persistence.Mission{Status: persistence.MissionStatus(r.Status), Notice: r.Notice, NextWakeAt: r.NextWakeAt, NotBefore: r.NotBefore, FailedTurns: r.FailedTurns}
	if r.Running {
		lease := now.Add(time.Minute)
		m.LeaseExpiresAt = &lease
	}
	return m.State(now)
}

func missionStatusText(d missionDetail) string {
	if state := d.state(); state.Kind == persistence.MissionStateFailing {
		return d.Status + ", held up. " + state.Failing
	}
	switch {
	case d.Running:
		return d.Status + ", a turn runs now"
	case d.Status == "WAITING_OPERATOR":
		return d.Status + ": it waits for your answer (vornikctl mission say)"
	case d.Status == "ACTIVE" && d.NotBefore != nil && d.NotBefore.After(time.Now()):
		return d.Status + ", asleep until " + d.NotBefore.Local().Format(time.DateTime+" MST")
	case d.Status == "ACTIVE" && d.NextWakeAt != nil:
		return d.Status + ", next turn at " + d.NextWakeAt.Local().Format(time.DateTime+" MST") + " or at the next event"
	case d.Status == "ACTIVE":
		return d.Status + ", next turn when a task ends or you write"
	}
	return d.Status
}

var missionSayCmd = &cobra.Command{
	Use:   "say <mission-id> <text>",
	Short: "Write to a mission: an answer, a change of course, a question",
	Args:  cobra.ExactArgs(2),
	RunE: func(_ *cobra.Command, args []string) error {
		return missionAct(args[0], "say", map[string]string{"text": args[1]}, "The mission reads it in its next turn.")
	},
}

var missionEditCmd = &cobra.Command{
	Use:   "edit <mission-id>",
	Short: "Change a mission's charter, model, daily token limit or the messages it sends you",
	Long: `Change what a mission works by. Give at least one of the flags; the rest
stays as it is. The charter is replaced whole: mission show prints the present
one.

The change takes effect at the next turn, which runs within 10 seconds unless
the mission is paused. It also ends a sleep at the daily limit. The admin audit
keeps the old and the new values.

--reports says how you get what the mission reports without waiting for an
answer: each at once, daily for one summary after 06:00 UTC, none for no
message. Every report also stands on the mission's page and in mission show.
--needs-you, --job-results and --status-notices switch the other messages on or
off: questions and what else waits for you, one line when a job ends, and its
sleep at a limit. With --needs-you off, questions stand only in the console.
Changing only these holds at once, for what comes after, and does not wake the
mission.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		body := map[string]any{}
		if cmd.Flags().Changed("charter-file") {
			charter, err := missionCharter(cmd.InOrStdin(), nil)
			if err != nil {
				return err
			}
			body["charter"] = charter
		}
		if cmd.Flags().Changed("model") {
			body["model"] = missionModel
		}
		if cmd.Flags().Changed("daily-tokens") {
			body["dailyTokens"] = missionDailyTokens
		}
		notify, err := missionNotify()
		if err != nil {
			return err
		}
		done := "The change takes effect at its next turn."
		if len(body) == 0 {
			done = "Its messages follow the new choice from now on."
		}
		if cmd.Flags().Changed("reports") {
			body["reports"] = missionReports
		}
		if len(notify) > 0 {
			body["notify"] = notify
		}
		if len(body) == 0 {
			return fmt.Errorf("give --charter-file, --model, --daily-tokens, --reports, --needs-you, --job-results or --status-notices")
		}
		return missionAct(args[0], "edit", body, done)
	},
}

func missionActionCmd(action, short, long, done string) *cobra.Command {
	return &cobra.Command{
		Use: action + " <mission-id>", Short: short, Long: long, Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return missionAct(args[0], action, struct{}{}, done)
		},
	}
}

func missionAct(id, action string, body any, done string) error {
	raw, err := postJSON(missionPath(id, action), body)
	if err != nil || missionJSONOut {
		return printOr(raw, err)
	}
	var out struct {
		Status  string `json:"status"`
		Changed bool   `json:"changed"`
		Note    string `json:"note"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if !out.Changed {
		done = "Nothing changed."
	}
	if out.Note != "" {
		done = out.Note
	}
	fmt.Printf("Mission %s is %s. %s\n", id, out.Status, done)
	return nil
}

// printOr prints a raw answer as JSON, or passes the error on.
func printOr(raw []byte, err error) error {
	if err != nil {
		return err
	}
	return passthroughJSON(raw)
}

func init() {
	missionCmd.PersistentFlags().StringVarP(&missionProject, "project", "p", "", "Project ID (required)")
	missionCmd.PersistentFlags().BoolVar(&missionJSONOut, "json", false, "Print the daemon's answer as JSON")
	_ = missionCmd.MarkPersistentFlagRequired("project")
	missionStartCmd.Flags().StringVar(&missionCharterFile, "charter-file", "", "Read the charter from this file; - reads standard input")
	missionStartCmd.Flags().StringVar(&missionModel, "model", "", "The mission's model, from the daemon's model catalogue (default: the model chat uses)")
	missionStartCmd.Flags().Int64Var(&missionDailyTokens, "daily-tokens", 0, "Tokens a day for the mission and all tasks below it (default: 5000000)")
	missionStartCmd.Flags().StringVar(&missionReports, "reports", "", "How its reports reach you: each (at once), daily (one summary) or none (the default)")
	missionStartCmd.Flags().StringVar(&missionStarterName, "from", "", "Begin with this ready-made starting point (mission starters lists them)")
	missionStartCmd.Flags().StringArrayVar(&missionAnswers, "set", nil, "An answer for --from, as question=answer; repeat it for each question")
	missionStartCmd.Flags().StringVar(&missionStarterWorkflow, "workflow", "", "The workflow that --from uses for its jobs (default: the first that mission starters names)")
	missionStartCmd.Flags().BoolVar(&missionPrint, "print", false, "With --from: print the finished charter and start nothing")
	missionEditCmd.Flags().StringVar(&missionCharterFile, "charter-file", "", "Read the new charter from this file; - reads standard input")
	missionEditCmd.Flags().StringVar(&missionModel, "model", "", "The new model, from the daemon's model catalogue; empty means the model chat uses")
	missionEditCmd.Flags().Int64Var(&missionDailyTokens, "daily-tokens", 0, "The new limit of tokens a day")
	missionEditCmd.Flags().StringVar(&missionReports, "reports", "", "How its reports reach you: each (at once), daily (one summary) or none")
	for _, c := range []*cobra.Command{missionStartCmd, missionEditCmd} {
		c.Flags().StringVar(&missionNeedsYou, "needs-you", "", "on or off: message you when it asks, a job waits for you or it cannot go on (a new mission: on)")
		c.Flags().StringVar(&missionJobResults, "job-results", "", "on or off: one line when a job ends or fails (a new mission: off)")
		c.Flags().StringVar(&missionStatusTold, "status-notices", "", "on or off: when it sleeps at a limit and goes on (a new mission: off)")
	}
	missionShowCmd.Flags().IntVarP(&missionMessages, "messages", "n", 10, "How many of the last messages to print (at most 50)")
	missionCmd.AddCommand(missionStartCmd, missionStartersCmd, missionListCmd, missionShowCmd, missionSayCmd, missionEditCmd,
		missionActionCmd("pause", "Pause a mission; its open tasks finish",
			"Pause a mission. A running turn stops and stores nothing more; open tasks finish, and their results wait for the resume.", "Open tasks finish; nothing new starts."),
		missionActionCmd("resume", "Resume a paused mission",
			"Resume a paused mission. It runs one turn over everything that happened meanwhile.", "It runs a turn within 10 seconds."),
		missionActionCmd("stop", "Stop a mission for good and cancel its open tasks",
			"Stop a mission for good. A running turn stops and every open task of the mission is cancelled, also tasks started by its tasks. A stopped mission cannot be resumed.", "Its open tasks were cancelled."),
		missionActionCmd("untaint", "Vouch for the outside text a mission has read",
			`A mission remembers which outside sources it and its tasks have read; mission
show lists them. Every task it creates starts with that list, so where taint
review is enforced, the task's writes to outside services wait for a person.

untaint clears the list: you say the text is harmless. Tasks that exist keep
their copy, and reading a source again puts it back. The text stays in the
mission's conversation. The clear is recorded in the admin audit.`, "Its next tasks start without outside sources."))
	rootCmd.AddCommand(missionCmd)
}
