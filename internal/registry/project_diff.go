package registry

import (
	"reflect"
	"strings"
)

// projectSettingsTasksRead names, as the project file does, the settings that
// differ between two versions of one project and that a running task may read
// after its start. Empty means the change cannot reach a running task, so it may
// load while one runs (GitHub #1373; config and hot reload design, "A busy
// project and a reload"). Fail-closed like workflowChangeIsStructural: only what
// neutralizeUnread lists is ignored, so a new field counts as read.
func projectSettingsTasksRead(active, staged *Project) []string {
	a, s := neutralizeUnread(active), neutralizeUnread(staged)
	if reflect.DeepEqual(a, s) {
		return nil
	}
	var names []string
	av, sv := reflect.ValueOf(a), reflect.ValueOf(s)
	for i := 0; i < av.NumField(); i++ {
		f := av.Type().Field(i)
		// An unexported field cannot be read here, so it is named to be safe.
		if f.IsExported() && reflect.DeepEqual(av.Field(i).Interface(), sv.Field(i).Interface()) {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			name = f.Name
		}
		names = append(names, name)
	}
	return names
}

// neutralizeUnread returns a copy of p without the settings that no running task
// reads. Before you add one, look up every reader of the field: the executor,
// what an agent's calls to the daemon check, and the write judge, which reads
// the description. The original is not changed.
func neutralizeUnread(p *Project) Project {
	c := *p
	c.DisplayName = ""
	c.ConfigAssistantEnabled = nil
	c.Assistant.Model = ""
	c.Chat.SystemPrefix = ""
	c.MaxConcurrentTasks = 0 // read when the next task is leased
	// Who may write to Vornik in Slack: checked on each message, by the channel.
	c.Slack.ChannelAllowlist = nil
	c.Slack.SenderAllowlist = nil
	c.Slack.AllowUnlistedSenders = false
	if p.Brief != nil {
		// PROJECT.md. What it fills in the project itself (description,
		// autonomy.goal) is compared there.
		b := *p.Brief
		b.DisplayName, b.Description, b.Goal, b.Audience = "", "", "", ""
		b.SuccessCriteria, b.OutOfScope, b.RiskCadence, b.Extra = "", "", "", nil
		c.Brief = &b
	}
	return c
}
