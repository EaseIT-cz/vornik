package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// The ready-made starting points of missions (GitHub #1345; missions design
// 10.22). The daemon holds them and fills them in.

var (
	missionStarterName     string
	missionStarterWorkflow string
	missionAnswers         []string
	missionPrint           bool
)

type missionNeed struct {
	Text   string `json:"text"`
	Fix    string `json:"fix"`
	Blocks bool   `json:"blocks"`
}

type missionStarter struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Purpose     string `json:"purpose"`
	Does        string `json:"does"`
	Asks        string `json:"asks"`
	DailyTokens int64  `json:"dailyTokens"`
	Questions   []struct {
		ID      string `json:"id"`
		Ask     string `json:"ask"`
		Example string `json:"example"`
		Default string `json:"default"`
	} `json:"questions"`
	Workflows []string      `json:"workflows"`
	Needs     []missionNeed `json:"needs"`
}

var missionStartersCmd = &cobra.Command{
	Use:   "starters",
	Short: "List the ready-made starting points for a mission, and what the project lacks for each",
	Args:  cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		raw, err := fetchJSON(missionPath("starters"))
		if err != nil || missionJSONOut {
			return printOr(raw, err)
		}
		var body struct {
			Starters []missionStarter `json:"starters"`
			Needs    []missionNeed    `json:"needs"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return err
		}
		printStarters(os.Stdout, body.Starters)
		printNeeds(os.Stdout, body.Needs)
		return nil
	},
}

func printStarters(w io.Writer, all []missionStarter) {
	for _, st := range all {
		_, _ = fmt.Fprintf(w, "%s: %s\n  %s\n  On its own: %s\n  Asks you:   %s\n  At most %d tokens a day.\n", st.ID, st.Name, st.Purpose, st.Does, st.Asks, st.DailyTokens)
		if len(st.Workflows) > 0 {
			_, _ = fmt.Fprintf(w, "  Workflow for its jobs: %s (or: --workflow)\n", st.Workflows[0])
		}
		for _, q := range st.Questions {
			_, _ = fmt.Fprintf(w, "  --set %s=\"...\"  %s", q.ID, q.Ask)
			if q.Default != "" {
				_, _ = fmt.Fprintf(w, " Default: %s.", q.Default)
			} else if q.Example != "" {
				_, _ = fmt.Fprintf(w, " Example: %s", q.Example)
			}
			_, _ = fmt.Fprintln(w)
		}
		printNeeds(w, st.Needs)
		_, _ = fmt.Fprintln(w)
	}
}

func printNeeds(w io.Writer, needs []missionNeed) {
	for _, n := range needs {
		word := "Know first"
		if n.Blocks {
			word = "Cannot start"
		}
		_, _ = fmt.Fprintf(w, "%s: %s %s\n", word, n.Text, n.Fix)
	}
}

// startFromStarter fills a starting point in and starts the charter it makes,
// or only prints it. What the project lacks goes to standard error.
func startFromStarter(cmd *cobra.Command, args []string) error {
	if len(args) > 0 || missionCharterFile != "" {
		return fmt.Errorf("give a charter or --from, not both")
	}
	answers := map[string]string{}
	for _, set := range missionAnswers {
		question, answer, ok := strings.Cut(set, "=")
		if !ok {
			return fmt.Errorf("--set takes question=answer, not %q", set)
		}
		answers[strings.TrimSpace(question)] = answer
	}
	raw, err := postJSON(missionPath("starters", missionStarterName), map[string]any{"workflow": missionStarterWorkflow, "answers": answers})
	if err != nil {
		return err
	}
	var filled struct {
		Charter     string        `json:"charter"`
		DailyTokens int64         `json:"dailyTokens"`
		Needs       []missionNeed `json:"needs"`
		Reports     bool          `json:"reports"`
	}
	if err := json.Unmarshal(raw, &filled); err != nil {
		return err
	}
	printNeeds(cmd.ErrOrStderr(), filled.Needs)
	if missionPrint {
		if missionJSONOut {
			return passthroughJSON(raw)
		}
		fmt.Println(filled.Charter)
		return nil
	}
	if missionDailyTokens != 0 {
		filled.DailyTokens = missionDailyTokens
	}
	return startMission(filled.Charter, filled.DailyTokens, filled.Reports)
}
