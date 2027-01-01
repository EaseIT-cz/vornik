package registry

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

// GitHub #1373 (production, 2026-12-25): the displayName of a busy project was
// changed, and the reload refused it together with a new project.

// unreadLeaves are the only settings whose change does not wait for running
// tasks, by Go field path (config and hot reload design, "A busy project and a
// reload", D1).
var unreadLeaves = []string{
	"Assistant.Model",
	"Brief.Audience",
	"Brief.Description",
	"Brief.DisplayName",
	"Brief.Extra",
	"Brief.Goal",
	"Brief.OutOfScope",
	"Brief.RiskCadence",
	"Brief.SuccessCriteria",
	"Chat.SystemPrefix",
	"ConfigAssistantEnabled",
	"DisplayName",
	"MaxConcurrentTasks",
	"Slack.AllowUnlistedSenders",
	"Slack.ChannelAllowlist",
	"Slack.SenderAllowlist",
}

// projectFieldsDecided names every field of Project. A new field fails
// TestProjectFields_EachIsDecided_1373 until someone looks up who reads it: if
// no running task does, add it to neutralizeUnread, unreadLeaves and the
// design's table; otherwise add it only here. It counts as read until then.
var projectFieldsDecided = strings.Fields(`
	ID DisplayName Description SwarmID DefaultWorkflowID AdaptiveCandidateWorkflows
	DefaultPriority MaxConcurrentTasks Autonomy Missions Permissions MCP Broker APIs
	CompanionPush Companion Budget Chat Recording Retention RepoScope Dependencies
	RateLimit TradingRateLimit Webhooks GitHubApp GitHub Git Workspace Forge Email Web
	Slack Voice Memory Firewall TaintLineage Verifiers Trading Brief Assistant
	HallucinationJudge Pedantic ConfigAssistantEnabled AcceptCallsFrom CanCallProjects
	AllowSpawn MaxCallDepth Lifecycle BacklogDeposits Narrator`)

func TestProjectFields_EachIsDecided_1373(t *testing.T) {
	decided := map[string]bool{}
	for _, f := range projectFieldsDecided {
		decided[f] = true
	}
	typ := reflect.TypeOf(Project{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if !decided[name] {
			t.Errorf("Project.%s is new: decide whether a running task reads it (see projectFieldsDecided)", name)
		}
		delete(decided, name)
	}
	for name := range decided {
		t.Errorf("Project.%s no longer exists; remove it from projectFieldsDecided", name)
	}
}

// leaf is one setting below Project: its path, and the way to reach it.
type leaf struct {
	path  string
	index []int
}

// leavesOf walks structs, and pointers to structs, down to the settings.
func leavesOf(typ reflect.Type, path string, index []int) []leaf {
	if typ.Kind() == reflect.Pointer && typ.Elem().Kind() == reflect.Struct {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return []leaf{{path: path, index: index}}
	}
	var out []leaf
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		p := f.Name
		if path != "" {
			p = path + "." + f.Name
		}
		out = append(out, leavesOf(f.Type, p, append(append([]int{}, index...), i))...)
	}
	return out
}

// at returns the leaf's value in p, allocating the pointers on the way.
func at(p *Project, index []int) reflect.Value {
	v := reflect.ValueOf(p).Elem()
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

// setNonZero gives v a value that differs from its zero value.
func setNonZero(t *testing.T, path string, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	default:
		t.Fatalf("%s: no value for kind %s; extend setNonZero", path, v.Kind())
	}
}

func TestProjectChange_OnlyTheListedLeavesAreUnread_1373(t *testing.T) {
	var got []string
	leaves := leavesOf(reflect.TypeOf(Project{}), "", nil)
	for _, l := range leaves {
		active, staged := &Project{}, &Project{}
		at(active, l.index) // both hold the pointers on the way, so only the leaf differs
		setNonZero(t, l.path, at(staged, l.index))
		if reflect.DeepEqual(active, staged) {
			t.Fatalf("%s: the test changed nothing", l.path)
		}
		if len(projectSettingsTasksRead(active, staged)) == 0 {
			got = append(got, l.path)
		}
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, unreadLeaves) {
		t.Errorf("of %d settings, these do not wait for a running task:\n got %v\nwant %v", len(leaves), got, unreadLeaves)
	}
}

func TestProjectSettingsTasksRead_NamesTheSettings_1373(t *testing.T) {
	active := &Project{ID: "p", DisplayName: "old", Brief: &ProjectBrief{DisplayName: "old"}}
	staged := &Project{ID: "p", DisplayName: "new", Brief: &ProjectBrief{DisplayName: "new"}, Description: "d"}
	staged.Permissions.AllowedTools = []string{"file_read"}
	got := projectSettingsTasksRead(active, staged)
	if want := []string{"description", "permissions"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if active.DisplayName != "old" || active.Brief.DisplayName != "old" || staged.Brief.DisplayName != "new" {
		t.Error("the comparison changed the projects it compares")
	}
}
