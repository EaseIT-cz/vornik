package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/ratings"
	"vornik.io/vornik/internal/skills"
)

// Companion MCP verbs for the knowledge-skill store
// (LLD 2026-07-07-knowledge-skill-store-design). skill_search/get/list
// require SkillRead; skill_propose requires SkillWrite; skill_approve/
// reject require SkillAdmin (the human gate). skill_feedback is
// deliberately NOT exposed here — usage signals come from the
// executor-trusted path, not a client.

const skillMaxBodyBytes = 65536 // 64 KiB, matches the remember content cap

// --- argument shapes -------------------------------------------------

type skillProposeArgs struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Body        string   `json:"body"`
	Domain      string   `json:"domain"`
	Tags        []string `json:"tags"`
	Roles       []string `json:"roles"`
	RepoScope   string   `json:"repo_scope"`
	Author      string   `json:"author"`
	// Global, when true, proposes a cross-project skill: once approved it
	// injects into EVERY project's roles, not just this key's project.
	Global bool `json:"global"`

	// Dedup-preflight dispositions (LLD §12.2). At most one may be set; both
	// unset is the default and a near-duplicate hit soft-blocks the write.
	//
	// Supersedes names the skill this one replaces. The target is RETIRED and
	// its body preserved — never overwritten, because §6 binds approval to a
	// body hash and an approved artifact must stay recoverable.
	Supersedes string `json:"supersedes"`
	// ConfirmDistinct asserts the skill is genuinely distinct from what the
	// preflight flagged. The value is the REQUIRED justification, stored on
	// the row: without it this degenerates into a reflex bypass in exactly the
	// state duplicates are most likely, and the guard becomes theatre.
	ConfirmDistinct string `json:"confirm_distinct"`
}

type skillSearchArgs struct {
	Query       string `json:"query"`
	RepoScope   string `json:"repo_scope"`
	Domain      string `json:"domain"`
	Role        string `json:"role"`
	Limit       int    `json:"limit"`
	StrictScope bool   `json:"strict_scope"`
}

type skillListArgs struct {
	RepoScope string `json:"repo_scope"`
	Maturity  string `json:"maturity"`
	Domain    string `json:"domain"`
	Limit     int    `json:"limit"`
}

type skillGetArgs struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	RepoScope string `json:"repo_scope"`
}

type skillModerateArgs struct {
	ID              string `json:"id"`
	Reason          string `json:"reason"`
	ExpectedVersion *int   `json:"expected_version"`
}

type skillSetGlobalArgs struct {
	ID     string `json:"id"`
	Global bool   `json:"global"`
}

// --- response shapes -------------------------------------------------

type skillSummary struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	Description           string    `json:"description"`
	Domain                string    `json:"domain,omitempty"`
	Tags                  []string  `json:"tags,omitempty"`
	Roles                 []string  `json:"roles,omitempty"`
	RepoScope             string    `json:"repo_scope,omitempty"`
	Maturity              string    `json:"maturity"`
	Version               int       `json:"version"`
	ProposedAt            time.Time `json:"proposed_at"`
	ProposalDateEstimated bool      `json:"proposal_date_estimated"`
	IsGlobal              bool      `json:"is_global,omitempty"`
}

func toSkillSummary(s *persistence.Skill) skillSummary {
	return skillSummary{
		ID: s.ID, Name: s.Name, Description: s.Description, Domain: s.Domain,
		Tags: s.Tags, Roles: s.Roles, RepoScope: s.RepoScope,
		Maturity: s.Maturity, Version: s.Version, IsGlobal: s.IsGlobal,
		ProposedAt: s.ProposedAt, ProposalDateEstimated: s.ProposalDateEstimated,
	}
}

func marshalSkill(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// --- handlers --------------------------------------------------------

func (s *Server) companionToolSkillPropose(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if !key.SkillWrite {
		return "", errors.New("this key lacks skill_write; ask the operator for `vornikctl companion grant --skill-write`")
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	var args skillProposeArgs
	if err := decodeToolArgs("skill_propose", raw, &args); err != nil {
		return "", err
	}
	args.Name = strings.TrimSpace(args.Name)
	args.Description = strings.TrimSpace(args.Description)
	if args.Name == "" || args.Description == "" || strings.TrimSpace(args.Body) == "" {
		return "", errors.New("name, description, and body are required")
	}
	if len(args.Body) > skillMaxBodyBytes {
		return "", fmt.Errorf("body exceeds %d bytes", skillMaxBodyBytes)
	}

	args.Supersedes = strings.TrimSpace(args.Supersedes)
	args.ConfirmDistinct = strings.TrimSpace(args.ConfirmDistinct)
	if args.Supersedes != "" && args.ConfirmDistinct != "" {
		return "", errors.New("pass either supersedes or confirm_distinct, not both: they are opposite answers to the same question")
	}

	sum := sha256.Sum256([]byte(args.Body))
	skill := &persistence.Skill{
		ID:                    persistence.GenerateID("skill"),
		ProjectID:             key.ProjectID,
		RepoScope:             effectiveRepoScope(key, args.RepoScope),
		Name:                  args.Name,
		Description:           args.Description,
		Body:                  args.Body,
		BodySHA256:            hex.EncodeToString(sum[:]),
		Domain:                strings.TrimSpace(args.Domain),
		Tags:                  args.Tags,
		Roles:                 args.Roles,
		Maturity:              persistence.SkillMaturityDraft,
		Version:               1,
		OriginClient:          key.ClientKind,
		OriginTask:            taskIDFromContext(ctx),
		Author:                strings.TrimSpace(args.Author),
		IsGlobal:              args.Global,
		DistinctJustification: args.ConfirmDistinct,
	}

	// The secrets checkpoint (GitHub #1746), before the preflight, which sends
	// the text to the embedding provider.
	if why, byType := skills.SecretRefusal(s.secretsDetector, skill); why != "" {
		s.recordSecretFindings(key.ProjectID, "", skills.CheckpointSkill, byType)
		return "", errors.New(why)
	}

	// Dedup preflight (§12.2). Skipped only when the author has already
	// answered a block with an explicit disposition — the answer IS the
	// acknowledgement, so re-blocking on it would be an infinite loop.
	if args.Supersedes == "" && args.ConfirmDistinct == "" {
		matches, err := s.runSkillDupePreflight(ctx, skill)
		if err != nil {
			return "", fmt.Errorf("preflight failed: %w", err)
		}
		if len(matches) > 0 {
			return marshalSkill(map[string]any{
				"blocked": true,
				"matches": matches,
				"note": "near-duplicate(s) found — nothing was written. Re-send with " +
					"`supersedes: \"<id>\"` to replace one (it is retired, its body kept), " +
					"or `confirm_distinct: \"<why these differ>\"` to author it anyway. " +
					"The justification is required and is recorded.",
			})
		}
	}

	// `supersedes` writes a NEW row and retires the target — it never
	// overwrites the target's body. An approved body is bound to a hash by §6
	// and is the audit trail for what an operator sanctioned; replacing it in
	// place would destroy the only copy.
	if args.Supersedes != "" {
		target, err := s.ownSkill(ctx, key, args.Supersedes)
		if err != nil {
			return "", fmt.Errorf("supersedes target %q: %w", args.Supersedes, err)
		}
		// A target sharing the candidate's natural key is not a supersede: it is
		// the SAME skill. Performing both halves — Upsert updates that row in
		// place, then SetMaturity retires it — destroys the skill and leaves the
		// name unwritable, because the retired row still holds the UNIQUE key.
		// That is how an operator-approved `rag-first` was lost on 2026-08-20.
		if sameSkillIdentity(skill, target) {
			return "", fmt.Errorf("supersedes %q names the same skill you are proposing "+
				"(%s/%s): that is a new VERSION, not a replacement. Re-send without "+
				"`supersedes` — an exact-key propose updates in place, bumps the version and "+
				"resets to draft, archiving the prior body",
				target.ID, skill.RepoScope, skill.Name)
		}
		skill.SupersedesID = target.ID
	}

	// Upsert so re-proposing the same (scope,name) edits in place: it
	// bumps the version and resets to draft, requiring fresh approval.
	// NOTE: Upsert preserves is_global on an EDIT (it never clears an
	// already-set flag); global:true only takes effect on a fresh create.
	// Use skill_set_global to change reach on an existing skill.
	stored, err := s.skillStore.Upsert(ctx, skill)
	if err != nil {
		return "", fmt.Errorf("propose failed: %w", err)
	}

	// Retire the superseded row only AFTER the replacement is durably stored,
	// so a failed write can never leave the catalogue with neither active.
	if skill.SupersedesID != "" {
		if err := s.skillStore.SetMaturity(ctx, skill.SupersedesID, persistence.SkillMaturityRetired); err != nil {
			return "", fmt.Errorf("stored %s but failed to retire superseded %s: %w", stored.ID, skill.SupersedesID, err)
		}
	}

	note := "proposed as draft — an operator must approve it before it activates"
	if stored.IsGlobal {
		note = "proposed as a GLOBAL draft (affects ALL projects once approved) — an operator must approve it before it activates"
	}
	out := map[string]any{
		"id":                      stored.ID,
		"name":                    stored.Name,
		"maturity":                stored.Maturity,
		"version":                 stored.Version,
		"proposed_at":             stored.ProposedAt,
		"proposal_date_estimated": stored.ProposalDateEstimated,
		"is_global":               stored.IsGlobal,
		"note":                    note,
	}
	if stored.SupersedesID != "" {
		out["supersedes"] = stored.SupersedesID
		out["superseded_note"] = "the superseded skill is retired; its body remains readable by id"
	}
	return marshalSkill(out)
}

// errSkillReadText is the refusal for a project skill without skill_read:
// the grant map's text and the handlers', word for word.
const errSkillReadText = "this key lacks skill_read; ask the operator for `vornikctl companion grant --skill-read`"

// builtinSkillMaturity marks a built-in in skill_search and skill_get.
const builtinSkillMaturity = "built-in"

// matchesSkillQuery is skill_search's filter: a case-insensitive substring of
// the name or the description; an empty query matches everything.
func matchesSkillQuery(q, name, description string) bool {
	return q == "" || strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(description), q)
}

// companionToolSkillSearch serves the built-in skills to every key that
// reaches it, and the project's skills to a skill_read key, each hit marked
// by its maturity (GitHub #1198; companion RAG-first guidance design §12.2
// item 1). A key without skill_read sees nothing of the project's skills.
func (s *Server) companionToolSkillSearch(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	var args skillSearchArgs
	if err := decodeToolArgs("skill_search", raw, &args); err != nil {
		return "", err
	}
	q := strings.ToLower(strings.TrimSpace(args.Query))
	domain := strings.TrimSpace(args.Domain)
	out := make([]skillSummary, 0)
	if domain == "" || domain == "vornik" {
		for _, b := range builtinSkills() {
			if matchesSkillQuery(q, b.Name, b.Description) {
				out = append(out, skillSummary{ID: builtinSkillPrefix + b.Name, Name: b.Name, Description: b.Description,
					Domain: "vornik", RepoScope: "*", Maturity: builtinSkillMaturity})
			}
		}
	}
	if !key.SkillRead {
		return marshalSkill(map[string]any{"skills": out, "count": len(out)})
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	// Search surfaces usable skills by default (active + trusted).
	skills, err := s.skillStore.List(ctx, key.ProjectID, persistence.SkillListFilter{
		RepoScope:     effectiveRepoScope(key, args.RepoScope),
		StrictScope:   args.StrictScope,
		Maturities:    []string{persistence.SkillMaturityActive, persistence.SkillMaturityTrusted},
		Domain:        domain,
		Role:          strings.TrimSpace(args.Role),
		Limit:         args.Limit,
		IncludeGlobal: true,
	})
	if err != nil {
		return "", fmt.Errorf("search failed: %w", err)
	}
	for _, sk := range skills {
		if matchesSkillQuery(q, sk.Name, sk.Description) {
			out = append(out, toSkillSummary(sk))
		}
	}
	return marshalSkill(map[string]any{"skills": out, "count": len(out)})
}

func (s *Server) companionToolSkillList(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if !key.SkillRead {
		return "", errors.New(errSkillReadText)
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	var args skillListArgs
	if err := decodeToolArgs("skill_list", raw, &args); err != nil {
		return "", err
	}
	var maturities []string
	if m := strings.TrimSpace(args.Maturity); m != "" {
		maturities = []string{m}
	}
	skills, err := s.skillStore.List(ctx, key.ProjectID, persistence.SkillListFilter{
		RepoScope:     effectiveRepoScope(key, args.RepoScope),
		Maturities:    maturities,
		Domain:        strings.TrimSpace(args.Domain),
		Limit:         args.Limit,
		IncludeGlobal: true,
	})
	if err != nil {
		return "", fmt.Errorf("list failed: %w", err)
	}
	out := make([]map[string]any, 0, len(skills))
	for _, sk := range skills {
		row, merr := skillSummaryMap(toSkillSummary(sk))
		if merr != nil {
			return "", merr
		}
		// The rollup summary per row. Capped by the caller's own limit, and
		// best-effort: a nil rollup omits the field rather than failing a
		// listing an operator uses to approve and retire skills.
		if line := s.skillRatingLine(ctx, sk); line != "" {
			row["rating_rollup"] = line
		}
		out = append(out, row)
	}
	return marshalSkill(map[string]any{"skills": out, "count": len(out)})
}

// companionToolSkillGet serves a built-in (`builtin:<name>`) to every key
// that reaches it, and a project skill to a skill_read key (GitHub #1198;
// companion RAG-first guidance design §12.2 item 1).
func (s *Server) companionToolSkillGet(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	var args skillGetArgs
	if err := decodeToolArgs("skill_get", raw, &args); err != nil {
		return "", err
	}
	if name, ok := strings.CutPrefix(strings.TrimSpace(args.ID), builtinSkillPrefix); ok {
		for _, b := range builtinSkills() {
			if b.Name == name {
				return marshalSkill(map[string]any{
					"id": builtinSkillPrefix + b.Name, "name": b.Name, "description": b.Description,
					"body": b.Body, "domain": "vornik", "repo_scope": "*", "maturity": builtinSkillMaturity,
				})
			}
		}
		return "", fmt.Errorf("no built-in skill %q; skill_search lists them", name)
	}
	if strings.TrimSpace(args.ID) == "" && strings.TrimSpace(args.Name) == "" {
		return "", errors.New("id or name is required")
	}
	if !key.SkillRead {
		return "", errors.New(errSkillReadText)
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	skill, err := s.resolveSkill(ctx, key, args.ID, args.Name, args.RepoScope)
	if err != nil {
		return "", err
	}
	out := map[string]any{
		"id": skill.ID, "name": skill.Name, "description": skill.Description,
		"body": skill.Body, "domain": skill.Domain, "tags": skill.Tags,
		"roles": skill.Roles, "repo_scope": skill.RepoScope,
		"maturity": skill.Maturity, "version": skill.Version,
		"proposed_at": skill.ProposedAt, "proposal_date_estimated": skill.ProposalDateEstimated,
		"is_global": skill.IsGlobal,
	}
	// What the people who saw this skill's output thought of THIS body — the
	// thing an agent with skill_admin would otherwise approve blind
	// (LLD 2026-09-08-execution-ratings-approval-paths-design §2.3).
	if line := s.skillRatingLine(ctx, skill); line != "" {
		out["rating_rollup"] = line
	}
	return marshalSkill(out)
}

func (s *Server) companionToolSkillApprove(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	return s.skillModerate(ctx, key, raw, persistence.SkillMaturityActive)
}

func (s *Server) companionToolSkillReject(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	return s.skillModerate(ctx, key, raw, persistence.SkillMaturityRetired)
}

// skillModerateTool is the tool name skillModerate serves for a target
// maturity, for the strict-argument error text.
func skillModerateTool(target string) string {
	if target == persistence.SkillMaturityActive {
		return "skill_approve"
	}
	return "skill_reject"
}

func (s *Server) skillModerate(ctx context.Context, key *persistence.APIKey, raw json.RawMessage, target string) (string, error) {
	if !key.SkillAdmin {
		return "", errors.New("this key lacks skill_admin; approving/rejecting skills requires `vornikctl companion grant --skill-admin`")
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	var args skillModerateArgs
	if err := decodeToolArgs(skillModerateTool(target), raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.ID) == "" {
		return "", errors.New("id is required")
	}
	if args.ExpectedVersion != nil && *args.ExpectedVersion <= 0 {
		return "", errors.New("expected_version must be positive")
	}
	// Confirm the skill exists in this key's project before mutating,
	// so a caller can't flip another project's skill by guessing an id.
	skill, err := s.ownSkill(ctx, key, args.ID)
	if err != nil {
		return "", err
	}
	// Apply the decision through the shared channel-neutral path so the
	// MCP, Telegram, and Slack surfaces can't diverge (the "corrected"
	// credit on rejecting an active/trusted skill lives there).
	decision := skills.Approve
	if target == persistence.SkillMaturityRetired {
		decision = skills.Reject
	}
	version := skill.Version
	if args.ExpectedVersion != nil {
		version = *args.ExpectedVersion
	}
	outcome, err := skills.ApplyDecisionForVersion(ctx, s.skillStore, args.ID, version, decision)
	if err != nil {
		return "", fmt.Errorf("set maturity failed: %w", err)
	}
	return marshalSkill(map[string]any{
		"id": skill.ID, "name": skill.Name, "maturity": outcome, "version": version,
		"body_sha256": skill.BodySHA256, // approval binds to the exact reviewed body
		"reason":      strings.TrimSpace(args.Reason),
	})
}

// companionToolSkillSetGlobal flips a skill's cross-project reach. It is
// SkillAdmin-gated (same human gate as approve/reject — marking a skill
// global fires it in EVERY project) and project-checked so a caller can
// only widen its OWN project's skills. Does not change maturity.
func (s *Server) companionToolSkillSetGlobal(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if !key.SkillAdmin {
		return "", errors.New("this key lacks skill_admin; changing a skill's global reach requires `vornikctl companion grant --skill-admin`")
	}
	if s.skillStore == nil {
		return "", errors.New("skill store not wired on this daemon")
	}
	var args skillSetGlobalArgs
	if err := decodeToolArgs("skill_set_global", raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.ID) == "" {
		return "", errors.New("id is required")
	}
	// Project-check before mutating: a caller can only flip a skill in
	// its own project (the home-project invariant — is_global widens
	// injection, never ownership).
	skill, err := s.ownSkill(ctx, key, args.ID)
	if err != nil {
		return "", err
	}
	if err := s.skillStore.SetGlobal(ctx, args.ID, args.Global); err != nil {
		return "", fmt.Errorf("set global failed: %w", err)
	}
	note := "skill is now project-only"
	if args.Global {
		note = "skill is now GLOBAL — it injects into ALL projects' roles"
	}
	return marshalSkill(map[string]any{
		"id": skill.ID, "name": skill.Name, "is_global": args.Global, "note": note,
	})
}

// errSkillNotFound is the one answer for a skill of another project and one
// that does not exist (GitHub #1400).
var errSkillNotFound = errors.New("skill not found in this project")

// ownSkill fetches a skill that the key's project owns.
func (s *Server) ownSkill(ctx context.Context, key *persistence.APIKey, id string) (*persistence.Skill, error) {
	skill, err := s.skillStore.GetByID(ctx, id)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return nil, fmt.Errorf("skill lookup failed: %w", err)
	}
	if err != nil || skill.ProjectID != key.ProjectID {
		return nil, errSkillNotFound
	}
	return skill, nil
}

// resolveSkill fetches a skill by id (scope-agnostic, project-checked)
// or by its scope-qualified natural key.
func (s *Server) resolveSkill(ctx context.Context, key *persistence.APIKey, id, name, repoScope string) (*persistence.Skill, error) {
	if strings.TrimSpace(id) != "" {
		skill, err := s.skillStore.GetByID(ctx, id)
		if err != nil && !errors.Is(err, persistence.ErrNotFound) {
			return nil, fmt.Errorf("skill lookup failed: %w", err)
		}
		if err != nil || !skillReadableByKey(skill, key, repoScope) {
			return nil, errSkillNotFound
		}
		return skill, nil
	}
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("either id or name is required")
	}
	list, err := s.skillStore.List(ctx, key.ProjectID, persistence.SkillListFilter{
		RepoScope:     effectiveRepoScope(key, repoScope),
		StrictScope:   true,
		Maturities:    []string{persistence.SkillMaturityActive, persistence.SkillMaturityTrusted},
		IncludeGlobal: true,
	})
	if err != nil {
		return nil, fmt.Errorf("skill not found: %w", err)
	}
	for _, skill := range list {
		if skill.Name == strings.TrimSpace(name) {
			return skill, nil
		}
	}
	return nil, errors.New("skill not found")
}

func skillReadableByKey(skill *persistence.Skill, key *persistence.APIKey, repoScope string) bool {
	if skill == nil || key == nil {
		return false
	}
	if skill.ProjectID != key.ProjectID && !skill.IsGlobal {
		return false
	}
	if skill.Maturity != persistence.SkillMaturityActive && skill.Maturity != persistence.SkillMaturityTrusted {
		return false
	}
	scope := effectiveRepoScope(key, repoScope)
	if scope == "" {
		return true
	}
	return skill.RepoScope == scope || skill.RepoScope == "*"
}

func taskIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(mcp.TaskIDHeaderKey{}).(string); ok {
		return v
	}
	return ""
}

// skillRatingLine is the rollup sentence for one skill body.
//
// Returns "" only when the rollup is not wired at all. It never returns an
// empty string for a wired daemon: "no evidence" has its own sentence, because
// an absent field reports "examined and clean" and means "never examined".
func (s *Server) skillRatingLine(ctx context.Context, sk *persistence.Skill) string {
	if s.ratingRollupRepo == nil || s.execSkillRepo == nil || sk == nil {
		return ""
	}
	return ratings.SkillApprovalLine(ctx, s.ratingRollupRepo, s.execSkillRepo, sk.ID, sk.BodySHA256)
}

// skillSummaryMap re-encodes a skillSummary as a map so the rollup can be
// added beside it without a second struct that would have to be kept in sync
// with the first.
func skillSummaryMap(sum skillSummary) (map[string]any, error) {
	b, err := json.Marshal(sum)
	if err != nil {
		return nil, fmt.Errorf("encode skill summary: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("decode skill summary: %w", err)
	}
	return m, nil
}
