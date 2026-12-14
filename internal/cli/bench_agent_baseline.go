package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
	"vornik.io/vornik/internal/registry"
)

// The verbs scripts/agentbench-reproduce.sh --compare-models runs between
// arms (GitHub #1000, public agent benchmark design §7.5): pin the bench
// swarm to one model, probe that the endpoint serves it, and check the
// models a batch actually observed.

var (
	benchPinSwarmFile    string
	benchPinSwarmKeep    string
	benchPinSwarmModel   string
	benchPinSwarmRestore bool
	benchPinSwarmFloor   int
	benchProbeEndpoint   string
	benchProbeModel      string
)

var benchAgentPinSwarmCmd = &cobra.Command{
	Use:   "pin-swarm",
	Short: "Pin every role of a swarm file to one model, or restore the original",
	Long: "Writes the swarm file with every role's model set to --model and its\n" +
		"modelFallback and modelTier removed, so a comparison arm runs exactly one\n" +
		"model. The original is kept at --keep; --restore writes it back.\n\n" +
		"It is stateless: it refuses a swarm file that is neither the kept original\n" +
		"nor the pin it would write, so a hand edit or another arm's pin is never\n" +
		"overwritten. It prints the pinned file's sha256.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if benchPinSwarmRestore {
			return restoreSwarmFile(benchPinSwarmFile, benchPinSwarmKeep)
		}
		sha, err := pinSwarmFile(benchPinSwarmFile, benchPinSwarmKeep, benchPinSwarmModel, benchPinSwarmFloor)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), sha)
		return nil
	},
}

var benchAgentProbeModelCmd = &cobra.Command{
	Use:   "probe-model",
	Short: "Check that an OpenAI-compatible endpoint lists and serves a model",
	Long: "GET <endpoint>/models must list --model, and one short completion must\n" +
		"answer under that id: a router that lists a model it cannot serve now\n" +
		"fails here, before a comparison arm spends hours on it. The key is read\n" +
		"from VORNIK_BENCH_MODEL_API_KEY, as bench agent bare reads it.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		// No redirects: one would carry the key to another host (review 31e9 F6).
		client := &http.Client{Timeout: probeModelTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		if err := probeModel(cmd.Context(), client,
			benchProbeEndpoint, os.Getenv("VORNIK_BENCH_MODEL_API_KEY"), benchProbeModel); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "ok  %s serves %s\n", benchProbeEndpoint, benchProbeModel)
		return nil
	},
}

func init() {
	f := benchAgentPinSwarmCmd.Flags()
	f.StringVar(&benchPinSwarmFile, "swarm-file", "", "the bench swarm file to pin (required)")
	f.StringVar(&benchPinSwarmKeep, "keep", "", "where the original is kept (required)")
	f.StringVar(&benchPinSwarmModel, "model", "", "the model every role is pinned to")
	f.BoolVar(&benchPinSwarmRestore, "restore", false, "write the kept original back and remove it")
	f.IntVar(&benchPinSwarmFloor, "min-role-max-tokens", 0, "raise every role's maxTokens below this to it, in the same pin (a reasoning model's room)")
	_ = benchAgentPinSwarmCmd.MarkFlagRequired("swarm-file")
	_ = benchAgentPinSwarmCmd.MarkFlagRequired("keep")
	p := benchAgentProbeModelCmd.Flags()
	p.StringVar(&benchProbeEndpoint, "endpoint", os.Getenv("VORNIK_BENCH_MODEL_ENDPOINT"), "OpenAI-compatible endpoint (…/v1)")
	p.StringVar(&benchProbeModel, "model", "", "the model id to probe")
	_ = benchAgentProbeModelCmd.MarkFlagRequired("model")
	benchAgentCmd.AddCommand(benchAgentPinSwarmCmd, benchAgentProbeModelCmd)
}

// pinSwarmFile pins file to model, keeping the original at keep, and returns
// the pinned bytes' sha256. The pin is always computed from the original (the
// kept copy when it exists), and a file equal to neither the original nor
// that pin is refused.
func pinSwarmFile(file, keep, model string, floor int) (string, error) {
	cur, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return "", fmt.Errorf("pin-swarm: %w", err)
	}
	orig := cur
	kept, err := os.ReadFile(filepath.Clean(keep))
	switch {
	case err == nil:
		orig = kept
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("pin-swarm: %w", err)
	default:
		// No kept original: the file must not already be a pin, or the pin
		// would be kept as the "original" and the real one lost for good.
		if m := pinnedModelOf(cur); m != "" {
			return "", fmt.Errorf("pin-swarm: %s is already pinned to %s and no original is kept at %s: "+
				"restore the swarm file from your config's source before pinning", file, m, keep)
		}
	}
	pinned, err := registry.PinSwarmRoles(orig, model, floor)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(cur, orig) && !bytes.Equal(cur, pinned) {
		held := "a hand edit"
		if m := pinnedModelOf(cur); m != "" {
			held = "it is pinned to " + m
		}
		return "", fmt.Errorf("pin-swarm: %s is neither the original kept at %s nor its pin to %s (%s): "+
			"restore it with --restore, or compare the two files", file, keep, model, held)
	}
	if kept == nil {
		if err := writeFileAtomic(keep, orig); err != nil {
			return "", fmt.Errorf("pin-swarm: keep the original: %w", err)
		}
	}
	if !bytes.Equal(cur, pinned) {
		if err := writeFileAtomic(file, pinned); err != nil {
			return "", fmt.Errorf("pin-swarm: %w", err)
		}
	}
	sum := sha256.Sum256(pinned)
	return hex.EncodeToString(sum[:]), nil
}

// restoreSwarmFile writes the kept original back and removes the copy. It
// refuses a kept copy of another swarm (review 31e9 F3).
func restoreSwarmFile(file, keep string) error {
	orig, err := os.ReadFile(filepath.Clean(keep))
	if err != nil {
		return fmt.Errorf("pin-swarm --restore: no kept original: %w", err)
	}
	cur, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return fmt.Errorf("pin-swarm --restore: %w", err)
	}
	if a, b := swarmIDOf(orig), swarmIDOf(cur); a == "" || a != b {
		return fmt.Errorf("pin-swarm --restore: %s holds swarm %q but %s is swarm %q: not its original", keep, a, file, b)
	}
	if err := writeFileAtomic(file, orig); err != nil {
		return fmt.Errorf("pin-swarm --restore: %w", err)
	}
	return os.Remove(keep)
}

// swarmIDOf returns a swarm file's swarmId, or "" when it does not parse.
func swarmIDOf(data []byte) string {
	sw, err := registry.ParseSwarmMarkdown(data, "swarm.md")
	if err != nil {
		return ""
	}
	return sw.ID
}

// writeFileAtomic writes a sibling temporary file and renames it over path,
// so a kill mid-write leaves the old file or the new one, never half of one
// (review 31e9 F2).
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

const (
	probeModelTimeout = 2 * time.Minute
	probeReplyLimit   = 1 << 20
)

// probeModel checks that endpoint lists model and answers one completion
// under that id (design §7.2 steps 1 and 4).
func probeModel(ctx context.Context, client *http.Client, endpoint, apiKey, model string) error {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" || strings.TrimSpace(model) == "" {
		return fmt.Errorf("probe-model: --endpoint and --model are required")
	}
	var listed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := probeCall(ctx, client, http.MethodGet, endpoint+"/models", apiKey, nil, &listed); err != nil {
		return err
	}
	ids := make([]string, 0, len(listed.Data))
	found := false
	for _, d := range listed.Data {
		ids = append(ids, d.ID)
		found = found || d.ID == model
	}
	if !found {
		sort.Strings(ids)
		return fmt.Errorf("probe-model: %s does not list %q (it lists %s): both models must be served by the "+
			"bench daemon's one agent endpoint; otherwise compare them by hand (docs: Run a model comparison)",
			endpoint, model, strings.Join(ids, ", "))
	}
	// 64, not 4 (GitHub #1053): a reasoning model behind Bedrock refused
	// max_tokens 4 with HTTP 400 and answered "stop" at 64. The probe checks
	// that the model answers under its own id, not how short it can be.
	body, err := json.Marshal(map[string]any{"model": model, "max_tokens": probeMaxTokens,
		"messages": []map[string]string{{"role": "user", "content": "Reply with OK."}}})
	if err != nil {
		return err
	}
	var reply struct {
		Model string `json:"model"`
	}
	err = probeCall(ctx, client, http.MethodPost, endpoint+"/chat/completions", apiKey, body, &reply)
	var refused *probeHTTPError
	if errors.As(err, &refused) && refused.status >= 400 && refused.status < 500 {
		// Some models refuse the max_tokens parameter itself (they take
		// max_completion_tokens): ask once more without it (review 83d7 F3).
		bare, mErr := json.Marshal(map[string]any{"model": model,
			"messages": []map[string]string{{"role": "user", "content": "Reply with OK."}}})
		if mErr != nil {
			return mErr
		}
		if err = probeCall(ctx, client, http.MethodPost, endpoint+"/chat/completions", apiKey, bare, &reply); err != nil {
			return fmt.Errorf("probe-model: %s lists %q, but a one-line completion returned HTTP %d, with max_tokens %d "+
				"and without it (%.300s); check the request against the provider's limits for this model",
				endpoint, model, refused.status, probeMaxTokens, refused.body)
		}
	}
	if err != nil {
		return err
	}
	if reply.Model != model {
		return fmt.Errorf("probe-model: %s lists %q but answered as %q: it cannot serve both models now "+
			"(a server holding one model at a time needs a restart between arms; compare by hand)",
			endpoint, model, reply.Model)
	}
	return nil
}

// probeMaxTokens is the completion cap the probe sends (GitHub #1053).
const probeMaxTokens = 64

// probeHTTPError is a non-200 answer, kept typed so probeModel can tell a
// refused request (4xx) from an endpoint that is down.
type probeHTTPError struct {
	url    string
	status int
	body   string
}

func (e *probeHTTPError) Error() string {
	return fmt.Sprintf("probe-model: %s: HTTP %d: %.300s", e.url, e.status, e.body)
}

func probeCall(ctx context.Context, client *http.Client, method, url, apiKey string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe-model: %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, probeReplyLimit))
	if err != nil {
		return fmt.Errorf("probe-model: read %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return &probeHTTPError{url: url, status: resp.StatusCode, body: string(raw)}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("probe-model: %s: %w", url, err)
	}
	return nil
}

var (
	benchAgentExpectModel       string
	benchAgentPinnedSwarmSHA256 string
	benchAgentRoleMaxTokens     int
	benchAgentRunSwarmFile      string
)

func init() {
	f := benchAgentRunCmd.Flags()
	f.StringVar(&benchAgentExpectModel, "expect-model", "",
		"the model every role is pinned to: recorded in the journal, and the run fails after writing it when a role was served another model")
	f.StringVar(&benchAgentPinnedSwarmSHA256, "pinned-swarm-sha256", "",
		"the pinned swarm file's sha256 (from bench agent pin-swarm), recorded in the journal")
	f.IntVar(&benchAgentRoleMaxTokens, "role-max-tokens", 0,
		"the floor pin-swarm raised role reply caps to: the run records each role's cap from --swarm-file, whose sha256 must equal --pinned-swarm-sha256")
	f.StringVar(&benchAgentRunSwarmFile, "swarm-file", "", "with --role-max-tokens: the pinned swarm file the daemon runs")
}

// stampRoleCaps records the raised role caps on the arm (GitHub #1004,
// design §12.50), read once, before the run, from the swarm file the pin
// names; a file whose hash is not the pin's is refused.
func stampRoleCaps(arm *agentbench.ArmFields, floor int, file, pinnedSHA string) error {
	if floor <= 0 {
		return nil
	}
	if file == "" || pinnedSHA == "" {
		return fmt.Errorf("--role-max-tokens needs --swarm-file and --pinned-swarm-sha256")
	}
	data, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != strings.TrimPrefix(pinnedSHA, "sha256:") {
		return fmt.Errorf("%s is not the pinned swarm file (sha256 %s, pin %s)", file, got, pinnedSHA)
	}
	caps, err := registry.SwarmRoleMaxTokens(data)
	if err != nil {
		return err
	}
	arm.RoleMaxTokensFloor, arm.RoleMaxTokens = floor, caps
	return nil
}

// stampPin records the pin in the journal's manifest and returns the
// mismatch, if any, which the run reports after writing the journal, so the
// evidence is kept (design §7.5 item 3).
func stampPin(j *agentbench.Journal, model, swarmSHA256 string) error {
	if model == "" {
		return nil
	}
	j.Manifest.PinnedModel = model
	j.Manifest.PinnedSwarmSHA256 = swarmSHA256
	return agentbench.CheckPinnedModel(*j)
}

// loadComparedArm loads one arm for compare: a journal file, or a directory
// of an arm's batch journals, merged (design §7.5, "compare on a
// directory"). Batch task files and journals renamed *.wrong-model.json are
// skipped. A pinned journal is re-checked against its pin either way.
func loadComparedArm(path string) (agentbench.Journal, error) {
	st, err := os.Stat(filepath.Clean(path))
	if err != nil {
		return agentbench.Journal{}, err
	}
	if !st.IsDir() {
		j, err := loadJournal(path)
		if err != nil {
			return j, err
		}
		return j, agentbench.CheckPinnedModel(j)
	}
	files, err := filepath.Glob(filepath.Join(path, "*.json"))
	if err != nil {
		return agentbench.Journal{}, err
	}
	var journals []agentbench.Journal
	for _, f := range files {
		base := filepath.Base(f)
		// Set-aside batches (a wrong-model pin, #1000; an upstream outage,
		// #996) are evidence, not results.
		if strings.HasSuffix(base, "-tasks.json") || strings.HasSuffix(base, ".wrong-model.json") || strings.HasSuffix(base, ".upstream.json") {
			continue
		}
		j, err := loadJournal(f)
		if err != nil {
			return agentbench.Journal{}, fmt.Errorf("%s: %w", base, err)
		}
		if err := agentbench.CheckPinnedModel(j); err != nil {
			return agentbench.Journal{}, fmt.Errorf("%s: %w", base, err)
		}
		journals = append(journals, j)
	}
	if len(journals) == 0 {
		return agentbench.Journal{}, fmt.Errorf("%s holds no journals", path)
	}
	merged := journals[0]
	if len(journals) > 1 {
		if merged, err = agentbench.MergeJournals(journals...); err != nil {
			return agentbench.Journal{}, err
		}
	}
	// A directory may hold a copied batch (review 31e9 F4): the same task
	// repeat twice would be counted twice. The merge leaves duplicates to the
	// calibration tally, so the directory loader refuses them itself.
	seen := map[string]bool{}
	for _, run := range merged.TaskRuns {
		k := fmt.Sprintf("%s#%d", run.TaskID, run.Repeat)
		if seen[k] {
			return agentbench.Journal{}, fmt.Errorf("%s: task %s repeat %d appears in two journals (a copied batch?): "+
				"each task repeat must be journaled once", path, run.TaskID, run.Repeat)
		}
		seen[k] = true
	}
	return merged, nil
}

// pinnedModelOf returns the one model every role of a swarm file names, or
// "" when the roles disagree or the file does not parse (design §7.5,
// review 551a F3: a refusal names the model a left-over pin holds).
func pinnedModelOf(data []byte) string {
	sw, err := registry.ParseSwarmMarkdown(data, "swarm.md")
	if err != nil || len(sw.Roles) == 0 {
		return ""
	}
	m := sw.Roles[0].Model
	for _, r := range sw.Roles {
		if r.Model != m || r.ModelFallback != "" || r.ModelTier != "" {
			return ""
		}
	}
	return m
}

// The noise a comparison is sized with when the operator has none of their
// own: the v10 calibration of the v3 measured set (137 tasks), GitHub #1000,
// design §7.5. On another set it is calibrated elsewhere, and the written
// rationale says so.
const (
	inheritedSigmaD = 0.4573
	inheritedSigmaN = 137
)

var (
	benchCmpPreRegArms    []string
	benchCmpPreRegDelta   float64
	benchCmpPreRegSigmaD  float64
	benchCmpPreRegSigmaN  int
	benchCmpPreRegTaskSet string
	benchCmpPreRegRepeats int
	benchCmpPreRegOut     string
)

var benchAgentComparisonPreRegCmd = &cobra.Command{
	Use:   "comparison-preregistration",
	Short: "Write the pre-registration for a two-model comparison",
	Long: "Writes a comparison pre-registration for two arms that differ only in their\n" +
		"model: metric acceptance_pass_rate, axis models, the pairs needed for\n" +
		"--target-delta. Without --sigma-d and --sigma-n it inherits the noise of the\n" +
		"v10 calibration on the v3 measured set and says so in its rationale.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if len(benchCmpPreRegArms) != 2 {
			return fmt.Errorf("--arms needs exactly two arm names")
		}
		tasks, err := loadTaskSet(benchCmpPreRegTaskSet)
		if err != nil {
			return err
		}
		digest, err := agentbench.DigestTasks(tasks)
		if err != nil {
			return err
		}
		p, err := comparisonPreRegistration(benchCmpPreRegArms[0], benchCmpPreRegArms[1], benchCmpPreRegDelta,
			benchCmpPreRegSigmaD, benchCmpPreRegSigmaN, digest, benchCmpPreRegRepeats)
		if err != nil {
			return err
		}
		raw, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(benchCmpPreRegOut, append(raw, '\n'), 0o600); err != nil {
			return err
		}
		if benchCmpPreRegSigmaD == 0 {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: sigma_d %.4f (n=%d) is inherited from the v10 calibration on the "+
				"v3 measured set; on another set the interval is calibrated elsewhere\n", inheritedSigmaD, inheritedSigmaN)
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s: %d pairs resolve a difference of %.2f\n",
			benchCmpPreRegOut, p.ComputedPairs, p.TargetDelta)
		return nil
	},
}

func init() {
	f := benchAgentComparisonPreRegCmd.Flags()
	f.StringSliceVar(&benchCmpPreRegArms, "arms", nil, "the two arm names, comma-separated")
	f.Float64Var(&benchCmpPreRegDelta, "target-delta", 0.10, "the difference in pass rate worth detecting")
	f.Float64Var(&benchCmpPreRegSigmaD, "sigma-d", 0, "your measured paired noise (0: inherit, see help)")
	f.IntVar(&benchCmpPreRegSigmaN, "sigma-n", 0, "the pairs sigma-d was measured over")
	f.StringVar(&benchCmpPreRegTaskSet, "tasks", "", "the task set the arms run")
	f.IntVar(&benchCmpPreRegRepeats, "repeats", 1, "runs per task in each arm")
	f.StringVar(&benchCmpPreRegOut, "out", "prereg.json", "where to write it")
	benchAgentCmd.AddCommand(benchAgentComparisonPreRegCmd)
}

// comparisonPreRegistration builds and validates a two-model comparison
// pre-registration (design §7.5). sigmaD 0 inherits the v3 calibration's
// noise. The repeats and the task set's digest go in the rationale until the
// pre-registration has fields for them (slice #1001).
func comparisonPreRegistration(armA, armB string, delta, sigmaD float64, sigmaN int, taskSetDigest string, repeats int) (agentbench.PreRegistration, error) {
	if armA == armB {
		return agentbench.PreRegistration{}, fmt.Errorf("the two arms are both %q: a comparison needs two models", armA)
	}
	noise := fmt.Sprintf("sigma_d %.4f over %d pairs, measured by the operator", sigmaD, sigmaN)
	if sigmaD == 0 {
		sigmaD, sigmaN = inheritedSigmaD, inheritedSigmaN
		noise = fmt.Sprintf("sigma_d %.4f over %d pairs, inherited from the v10 calibration on the v3 measured set; "+
			"on any other set the interval is calibrated elsewhere", sigmaD, sigmaN)
	}
	pairs, err := agentbench.RequiredPairs(sigmaD, delta)
	if err != nil {
		return agentbench.PreRegistration{}, err
	}
	p := agentbench.PreRegistration{
		Kind:            agentbench.RunKindComparison,
		Arms:            []string{armA, armB},
		Metric:          acceptancePassRateMetric,
		TargetDelta:     delta,
		SigmaD:          sigmaD,
		SigmaN:          sigmaN,
		ComputedPairs:   pairs,
		IndependentAxes: []string{"models"},
		Repeats:         repeats,
		Rationale: fmt.Sprintf("Two-model comparison written by scripts/agentbench-reproduce.sh --compare-models: "+
			"the arms differ only in the model every role is pinned to. Task set digest %s, %d repeat(s) per task. "+
			"Noise: %s. Target: a pass-rate difference of %.2f.", taskSetDigest, repeats, noise, delta),
	}
	return p, p.Validate()
}
