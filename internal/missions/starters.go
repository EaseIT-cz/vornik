package missions

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taskcreate"
)

// Ready-made starting points (GitHub #1345; design 10.22). A starting point is
// data; filled in it is a charter, and everything after that is a normal start.

//go:embed starters.yaml
var startersYAML []byte

// What the uses list of a starting point knows.
const (
	usesWeb   = "web"
	usesFiles = "files"
)

// Starter is one starting point.
type Starter struct {
	ID      string   `yaml:"id" json:"id"`
	Name    string   `yaml:"name" json:"name"`
	Purpose string   `yaml:"purpose" json:"purpose"`
	Does    string   `yaml:"does" json:"does"`
	Asks    string   `yaml:"asks" json:"asks"`
	Uses    []string `yaml:"uses" json:"uses"`
	// NeedsWorkflow is the one workflow this starting point cannot do without.
	NeedsWorkflow string            `yaml:"needs_workflow" json:"needsWorkflow,omitempty"`
	DailyTokens   int64             `yaml:"daily_tokens" json:"dailyTokens"`
	Questions     []StarterQuestion `yaml:"questions" json:"questions"`
	Charter       string            `yaml:"charter" json:"-"`
	// Reports: its instructions tell the operator news with a report, which is
	// only sent when that switch is on (GitHub #1377).
	Reports bool `yaml:"-" json:"reports,omitempty"`
}

// StarterQuestion is one blank of the charter.
type StarterQuestion struct {
	ID      string `yaml:"id" json:"id"`
	Ask     string `yaml:"ask" json:"ask"`
	Example string `yaml:"example" json:"example,omitempty"`
	Default string `yaml:"default" json:"default,omitempty"`
	// Lines: every line of the answer is an item of a list.
	Lines bool `yaml:"lines" json:"lines,omitempty"`
}

// Need is something a project lacks for a starting point, with the way to fix it.
type Need struct {
	Text string `json:"text"`
	Fix  string `json:"fix"`
	// Blocks: a mission could not do its work at all.
	Blocks bool `json:"blocks"`
}

// StarterOffer is a starting point as one project can use it.
type StarterOffer struct {
	Starter
	// Workflows are those a mission may start here, the suggested one first.
	Workflows []string `json:"workflows"`
	Needs     []Need   `json:"needs"` // of this one; StarterList has the others
}

// StarterList is what a project can start from. Needs holds for all of them.
type StarterList struct {
	Starters []StarterOffer `json:"starters"`
	Needs    []Need         `json:"needs"`
}

// StarterCharter is a charter ready to read, edit and start.
type StarterCharter struct {
	Charter     string `json:"charter"`
	DailyTokens int64  `json:"dailyTokens"`
	Needs       []Need `json:"needs"`
	Reports     bool   `json:"reports,omitempty"` // as in Starter
}

func loadStarters() ([]Starter, error) {
	var out []Starter
	err := yaml.Unmarshal(startersYAML, &out)
	for i := range out {
		out[i].Reports = strings.Contains(out[i].Charter, ToolReport)
	}
	return out, err
}

// Starters lists the starting points and what the project lacks for each.
func (s *Service) Starters(projectID string) (StarterList, error) {
	project := s.Project(projectID)
	if project == nil || project.IsArchived() {
		return StarterList{}, invalid("there is no active project %q", projectID)
	}
	all, err := loadStarters()
	if err != nil {
		return StarterList{}, fmt.Errorf("the starting points: %w", err)
	}
	workflows := s.missionWorkflows(project)
	web, files := s.webToolsOf(project.ID), []string{"file_write"}
	list := StarterList{Needs: s.projectNeeds(project, len(workflows) > 0)}
	for _, st := range all {
		o := StarterOffer{Starter: st, Workflows: workflows, Needs: []Need{}}
		if st.NeedsWorkflow != "" && len(workflows) > 0 {
			o.only(st.NeedsWorkflow)
		}
		if slices.Contains(st.Uses, usesFiles) {
			o.require(s.ableTo(project, workflows, files), noFileTool)
		}
		if slices.Contains(st.Uses, usesWeb) { // last, so that it decides the order
			o.require(s.ableTo(project, workflows, web), noWebTool)
		}
		list.Starters = append(list.Starters, o)
	}
	return list, nil
}

// FillStarter puts the answers into a starting point's charter. It starts
// nothing. An empty workflow means the suggested one.
func (s *Service) FillStarter(projectID, id, workflow string, answers map[string]string) (StarterCharter, error) {
	list, err := s.Starters(projectID)
	if err != nil {
		return StarterCharter{}, err
	}
	offers := list.Starters
	i := slices.IndexFunc(offers, func(o StarterOffer) bool { return o.ID == id })
	if i < 0 {
		names := make([]string, len(offers))
		for i, o := range offers {
			names[i] = o.ID
		}
		return StarterCharter{}, invalid("there is no starting point %q; there are: %s", id, strings.Join(names, ", "))
	}
	o := offers[i]
	needs := slices.Concat(o.Needs, list.Needs)
	for _, n := range needs {
		if n.Blocks {
			return StarterCharter{}, invalid("%s %s", n.Text, n.Fix)
		}
	}
	if workflow == "" {
		workflow = o.Workflows[0]
	} else if !slices.Contains(o.Workflows, workflow) {
		return StarterCharter{}, invalid("a mission of this project cannot use the workflow %q; it can use: %s", workflow, strings.Join(o.Workflows, ", "))
	}
	blanks := []string{"{workflow}", workflow}
	known := map[string]bool{}
	var open []string
	for _, q := range o.Questions {
		known[q.ID] = true
		answer := strings.TrimSpace(answers[q.ID])
		if answer == "" {
			answer = q.Default
		}
		if answer == "" {
			open = append(open, fmt.Sprintf("%s (%s)", q.ID, q.Ask))
			continue
		}
		blanks = append(blanks, "{"+q.ID+"}", q.layOut(answer))
	}
	for name := range answers {
		if !known[name] {
			return StarterCharter{}, invalid("%q is not a question of %s", name, id)
		}
	}
	if len(open) > 0 {
		return StarterCharter{}, invalid("still to answer: %s", strings.Join(open, "; "))
	}
	// One pass: a blank inside an answer stays as it was typed.
	charter, err := s.checkCharter(strings.NewReplacer(blanks...).Replace(o.Charter))
	return StarterCharter{Charter: charter, DailyTokens: o.DailyTokens, Needs: needs, Reports: o.Reports}, err
}

// layOut writes an answer as the charter shows it: a list for lines, one line
// for the rest.
func (q StarterQuestion) layOut(answer string) string {
	if !q.Lines {
		return strings.Join(strings.Fields(answer), " ")
	}
	var out []string
	for _, line := range strings.Split(answer, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, "- "+line)
		}
	}
	return strings.Join(out, "\n")
}

// only leaves the one workflow that the starting point needs, and says so when
// the project cannot run it (GitHub #1372).
func (o *StarterOffer) only(workflow string) {
	if slices.Contains(o.Workflows, workflow) {
		o.Workflows = []string{workflow}
		return
	}
	o.Workflows = []string{}
	o.Needs = append(o.Needs, Need{Blocks: true, Text: fmt.Sprintf("This one needs the workflow %q, and a mission cannot start it in this project.", workflow),
		Fix: "It ships with Vornik as configs/workflows/" + workflow + ".md and runs in a swarm that has the role researcher, such as assistant-swarm. If the project file lists missions.workflows, name it there."})
}

// require puts the workflows that are able to do the job first, and says so
// when there is none.
func (o *StarterOffer) require(able []string, lacking Need) {
	if len(o.Workflows) == 0 {
		return // said for the whole project
	}
	if len(able) == 0 {
		o.Needs = append(o.Needs, lacking)
	}
	o.Workflows = slices.Clone(o.Workflows)
	slices.SortStableFunc(o.Workflows, func(a, b string) int {
		return boolRank(slices.Contains(able, b)) - boolRank(slices.Contains(able, a))
	})
}

// missionWorkflows lists the workflows a mission may start in the project, the
// suggested one first.
func (s *Service) missionWorkflows(project *registry.Project) []string {
	all := []string{}
	swarm := s.Config.GetSwarm(project.SwarmID)
	if swarm == nil {
		return all
	}
	allowed := project.Missions.Workflows
	for _, wf := range s.Config.ListWorkflows() {
		if (len(allowed) > 0 && !slices.Contains(allowed, wf.ID)) || len(taskcreate.MissingRoles(wf, swarm)) > 0 {
			continue
		}
		all = append(all, wf.ID)
	}
	slices.Sort(all)
	for _, first := range []string{project.DefaultWorkflowID, "research"} { // the last one moved leads
		slices.SortStableFunc(all, func(a, b string) int { return boolRank(b == first) - boolRank(a == first) })
	}
	return all
}

func boolRank(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

var noWebTool = Need{Text: "No workflow of this project has a connected tool that Vornik knows as a web reader, so its jobs may not be able to read web pages.",
	Fix: "Add a server with web_fetch, such as the scraper, under mcp.servers in the project file, and allow its tool for the role that does the research. If it is there already, look whether it is connected."}

var noFileTool = Need{Text: "No workflow of this project has a role that may write files, so its jobs may not be able to save the page.",
	Fix: "Allow file_write for the role that does the research, in the swarm, and in permissions.allowedTools of the project file when it has that list."}

// projectNeeds is what the project lacks for any mission.
func (s *Service) projectNeeds(project *registry.Project, hasWorkflow bool) []Need {
	needs := []Need{}
	if !hasWorkflow {
		needs = append(needs, Need{Blocks: true, Text: "This project has no workflow that a mission may start.",
			Fix: "Add one that the project's swarm can run, for example research. If the project file lists missions.workflows, name it there."})
	}
	if project.Autonomy.RequireApproval {
		needs = append(needs, Need{Text: "Every job of a mission waits for your approval in this project.",
			Fix: "Approve the jobs as they come, or change autonomy.requireApproval in the project file."})
	}
	if s.Reaches != nil && !s.Reaches(project.ID) {
		needs = append(needs, Need{Text: "No channel brings you this project's questions. They stand only in the console, under Needs you.",
			Fix: "Set steering_operator_alert in the daemon's configuration to get them on Telegram, Slack or by e-mail."})
	}
	return needs
}

// webTools are the names that Vornik knows web readers by.
var webTools = []string{"web_fetch", "web_search", "fetch", "search"}

// webToolsOf are the web readers that the project's connected servers offer now.
func (s *Service) webToolsOf(projectID string) (out []string) {
	if s.Tools == nil {
		return nil
	}
	for _, tool := range s.Tools(projectID) {
		if agenttools.IsMCPTool(tool) && slices.Contains(webTools, agenttools.BareToolName(tool)) {
			out = append(out, tool)
		}
	}
	return out
}

// ableTo are those of the workflows in which the role of a step may use one of
// the tools.
func (s *Service) ableTo(project *registry.Project, workflows, tools []string) (able []string) {
	swarm := s.Config.GetSwarm(project.SwarmID)
	for _, wf := range s.Config.ListWorkflows() {
		if !slices.Contains(workflows, wf.ID) {
			continue
		}
		for _, role := range swarm.Roles {
			uses := false
			for _, step := range wf.Steps {
				uses = uses || step.Role == role.Name
			}
			if uses && slices.ContainsFunc(tools, project.ToolAllowlist(role).Admits) {
				able = append(able, wf.ID)
				break
			}
		}
	}
	return able
}
