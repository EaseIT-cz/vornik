package agentadmin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/companionpush"

	"vornik.io/vornik/internal/registry"
)

// Schedules (agent-administered Vornik design §17). The renderer emits
// broker.schedule; the registry's loader validates it (cron, zone, the
// hourly floor, the inputs against the input schema), and the renderer runs
// that same check over its own output, so the two cannot disagree.

// maxScheduleInputBytes bounds a schedule's fixed inputs.
const maxScheduleInputBytes = 2048

// renderSchedule turns the agent's schedule into broker.schedule's JSON flow
// mapping, which is valid YAML. "" for none.
func renderSchedule(in *ScheduleInput, ns string) (string, string) {
	if in == nil {
		return "", ""
	}
	if len(in.Inputs) > maxScheduleInputBytes {
		return "", fmt.Sprintf("the schedule's inputs are over %d bytes", maxScheduleInputBytes)
	}
	inputs := map[string]any{}
	if len(bytes.TrimSpace(in.Inputs)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(in.Inputs))
		dec.UseNumber()
		if err := dec.Decode(&inputs); err != nil {
			return "", "the schedule's inputs must be a JSON object"
		}
	}
	m := map[string]any{"cron": strings.TrimSpace(in.Cron), "timezone": strings.TrimSpace(in.Timezone), "inputs": inputs}
	if n := notifyMap(in.Notify, ns); n != nil {
		m["notify"] = n
	}
	out, err := canonicalOf(m)
	if err != nil {
		return "", "the schedule's inputs must be a JSON object"
	}
	return string(out), ""
}

// notifyMap renders a schedule's push target (#1114 part 3): the URL and,
// when a credential is named, its secret reference. nil for none.
func notifyMap(n *ScheduleNotifyInput, ns string) map[string]any {
	if n == nil {
		return nil
	}
	m := map[string]any{"url": strings.TrimSpace(n.URL)}
	if c := strings.TrimSpace(n.Credential); c != "" {
		m["token_from"] = "secret://" + ns + "/" + c
	}
	return m
}

// scheduleSignature is the schedule's part of the reach signature: the
// canonical JSON of cron, zone (an empty zone is UTC) and inputs. "" for
// none, so a workflow without a schedule keeps the hash it had before
// schedules existed.
func scheduleSignature(s *registry.BrokerSchedule) (string, error) {
	if s == nil {
		return "", nil
	}
	tz := strings.TrimSpace(s.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	inputs := s.Inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	m := map[string]any{"cron": strings.TrimSpace(s.Cron), "timezone": tz, "inputs": inputs}
	if s.Notify != nil {
		// #1114 part 3: the push target is approved with the schedule (the
		// URL and the reference, never a value).
		m["notify"] = map[string]any{"url": strings.TrimSpace(s.Notify.URL), "token_from": strings.TrimSpace(s.Notify.TokenFrom)}
	}
	raw, err := canonicalOf(m)
	return string(raw), err
}

// scheduleSentence is what the approval says about running unattended: the
// schedule in words and its zone; or, when an approved schedule is dropped,
// that it stops. The inputs are the requester's text: scheduleInputs.
func scheduleSentence(id string, s *registry.BrokerSchedule, prev *WorkflowState) string {
	if s == nil {
		if prev != nil && prev.Loaded != nil && prev.Loaded.Broker != nil && prev.Loaded.Broker.Schedule != nil {
			return " It will no longer run automatically."
		}
		return ""
	}
	tz := strings.TrimSpace(s.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	with := ""
	if len(s.Inputs) > 0 {
		with = ", with the inputs shown on the approval page"
	}
	return fmt.Sprintf(" It will also run %q automatically, %s (%s)%s%s.", id, describeCron(s.Cron), tz, with, notifyClause(s.Notify))
}

// scheduleInputs is what every scheduled run starts with, for the approval
// page; nil without a schedule or inputs.
func scheduleInputs(s *registry.BrokerSchedule) []CallerText {
	if s == nil || len(s.Inputs) == 0 {
		return nil
	}
	inputs, err := canonicalOf(s.Inputs)
	if err != nil {
		return nil
	}
	return []CallerText{{Label: "The inputs of each automatic run", Text: string(inputs)}}
}

var monthNames = []string{"", "January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

var dayNames = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// describeCron says a 5-field cron in plain words, for the forms it can say
// exactly: a single value, a comma list or "*" in each field. Anything else
// (steps, ranges, names, day-of-month together with day-of-week, which cron
// ORs) is shown as the expression itself: the sentence never guesses (review
// 20261002-6a3f R6).
func describeCron(expr string) string {
	fallback := "on the cron schedule `" + strings.TrimSpace(expr) + "`"
	f := strings.Fields(expr)
	if len(f) != 5 {
		return fallback
	}
	minute, mok := values(f[0], 0, 59)
	hour, hok := values(f[1], 0, 23)
	dom, dok := values(f[2], 1, 31)
	month, monok := values(f[3], 1, 12)
	dow, wok := values(f[4], 0, 7)
	if !mok || !hok || !dok || !monok || !wok || len(minute) != 1 || (dom != nil && dow != nil) {
		return fallback
	}
	var when string
	switch {
	case hour == nil && dom == nil && month == nil && dow == nil:
		return fmt.Sprintf("at minute %d of every hour", minute[0])
	case len(hour) == 1:
		when = fmt.Sprintf("at %02d:%02d", hour[0], minute[0])
	default:
		return fallback
	}
	switch {
	case dom != nil && month == nil:
		return when + " on " + dayWord(dom) + " of every month"
	case dom != nil:
		return when + " on " + dayWord(dom) + " of " + names(month, monthNames)
	case dow != nil && month == nil:
		return when + " on " + names(dow, dayNames)
	case dow != nil:
		return when + " on " + names(dow, dayNames) + " in " + names(month, monthNames)
	case month != nil:
		return when + " every day in " + names(month, monthNames)
	}
	return when + " every day"
}

// values parses "*" (nil, ok) or a comma list of numbers in [lo, hi].
func values(field string, lo, hi int) ([]int, bool) {
	if field == "*" {
		return nil, true
	}
	var out []int
	for _, part := range strings.Split(field, ",") {
		n, err := strconv.Atoi(part)
		if err != nil || n < lo || n > hi {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func dayWord(days []int) string {
	if len(days) == 1 {
		return "day " + strconv.Itoa(days[0])
	}
	parts := make([]string, len(days))
	for i, d := range days {
		parts[i] = strconv.Itoa(d)
	}
	return "days " + joinWords(parts)
}

func names(vals []int, table []string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = table[v]
	}
	return joinWords(parts)
}

// joinWords is "a", "a and b", "a, b and c".
func joinWords(parts []string) string {
	if len(parts) <= 1 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// DescribeSchedule is a schedule in words with its zone, as the approval
// sentence and list_my_setup say it.
func DescribeSchedule(s *registry.BrokerSchedule) string {
	if s == nil {
		return ""
	}
	tz := strings.TrimSpace(s.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	return describeCron(s.Cron) + " (" + tz + ")"
}

// notifyClause is what the approval says about a schedule's push target
// (#1114 part 3), and about the credential sent there (GitHub #1705: it only
// said when none is sent). The renderer has no secret source, so it cannot
// tell whether the credential is set, and says both cases.
func notifyClause(n *registry.ScheduleNotify) string {
	if n == nil {
		return ""
	}
	out := fmt.Sprintf(", and tell %s when each run ends or needs you (the run's id, state and workflow, and its write actions' states", strings.TrimSpace(n.URL))
	name := refName(n.TokenFrom)
	if name == "" {
		return out + "; with no bearer)"
	}
	return out + fmt.Sprintf("), with your stored credential %s as the bearer: its value is sent to %s each time (with no bearer while %s is unset)", name, hostOf(n.URL), name)
}

// refName is the credential name of a secret:// reference, "" for none.
func refName(ref string) string {
	ref = strings.TrimSpace(ref)
	return ref[strings.LastIndex(ref, "/")+1:]
}

// checkScheduleNotify refuses a push target the daemon could never use for
// this project: no push at all, a URL outside the project's reach, a bad
// credential name (#1114 part 3, change 2); and a credential that is not the
// push's own, or would cross the network unencrypted (GitHub #1705).
func checkScheduleNotify(st *State, p *ProjectState, n *ScheduleNotifyInput) string {
	if n == nil {
		return ""
	}
	if !st.PushOn {
		return "this daemon does not push (companion push is off), so a schedule cannot name a push target"
	}
	if err := companionpush.ValidateNotifyURL(n.URL, p.PushAllowed); err != nil {
		return "schedule." + err.Error()
	}
	if c := strings.TrimSpace(n.Credential); c != "" && (!credentialRe.MatchString(c) || !agentns.ValidSecretName(c)) {
		return fmt.Sprintf("the schedule's push credential %q must be A-Z, 0-9 or _ and start with a letter", c)
	}
	if c := strings.TrimSpace(n.Credential); c != "" {
		if err := companionpush.ValidateBearerURL(n.URL); err != nil {
			return "schedule." + err.Error()
		}
		return PushCredentialRefusal(st, c)
	}
	return ""
}
