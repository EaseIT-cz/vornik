package executor

// GitHub #965 (github-app-channel design, "Phase 2b", "Slice 4 staging" and
// "where the proposal is declared", option C): staging a workflow's
// top-level daemon-tool proposals. A batch file of forge.close_issue items
// stages one row per valid item, each checked by the daemon; the rows
// promote to /inbox on COMPLETED like any proposal.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/outputguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// closeProposalWait is how long after a proposal the same (repo, issue) may
// be proposed again (Phase 2b item 4: 4 weeks).
const closeProposalWait = 28 * 24 * time.Hour

// closeItem is one forge.close_issue batch item.
type closeItem struct {
	Repo        string `json:"repo"`
	Issue       int    `json:"issue"`
	Reason      string `json:"reason"`
	DuplicateOf int    `json:"duplicate_of"`
	Sha         string `json:"sha"`
	Comment     string `json:"comment"`
}

// closeItemKind is the row kind of a (repo, issue): the action, the issue and
// the first 6 hex characters of the sha256 of the repo lowercased.
func closeItemKind(action, repo string, issue int) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo)))
	return fmt.Sprintf("%s_%d_%s", action, issue, hex.EncodeToString(sum[:])[:6])
}

// batchRows builds the rows of one top-level daemon proposal.
func (e *Executor) batchRows(ctx context.Context, task *persistence.Task, wf *registry.Workflow,
	prop registry.BrokerProposal, arts []*persistence.Artifact, now time.Time) ([]*persistence.BrokerAction, error) {
	ttl, _ := prop.EffectiveApprovalTTL()
	row := func(kind, status string, args []byte) *persistence.BrokerAction {
		if args == nil {
			args = []byte(`{}`)
		}
		sum, _ := approval.CanonicalSHA256(args)
		r := &persistence.BrokerAction{ProjectID: task.ProjectID, TaskID: task.ID, WorkflowID: wf.ID,
			ActionKind: kind, Tool: prop.Tool, ArgsJSON: args, ArgsSHA256: sum, Status: status,
			CreatedAt: now, ExpiresAt: now.Add(ttl)}
		if task.CreatedByAPIKeyID != nil {
			r.APIKeyID = *task.CreatedByAPIKeyID
		}
		return r
	}
	refuse := func(why string) ([]*persistence.BrokerAction, error) {
		e.logger.Warn().Str("task_id", task.ID).Str("action", prop.Action).Str("reason", why).
			Msg("broker actions: close batch refused")
		return []*persistence.BrokerAction{row(prop.Action, persistence.BrokerActionProposalInvalid, nil)}, nil
	}
	p := e.workflows.GetProject(task.ProjectID)
	if p == nil {
		return refuse("project not loaded")
	}
	iss := p.Forge.Issues
	if iss.DryRun {
		e.logger.Info().Str("task_id", task.ID).Msg("broker actions: forge.issues.dry_run is on; no close row is staged (the report lists the proposals)")
		return nil, nil
	}
	if !iss.CloseBatchesEnabled {
		return refuse("forge.issues.close_batches_enabled is off")
	}
	items, missing, why, err := e.readCloseBatch(ctx, prop, arts, iss.MaxCloseProposalsPerRun)
	switch {
	case err != nil:
		return nil, err
	case missing:
		return []*persistence.BrokerAction{row(prop.Action, persistence.BrokerActionProposalMissing, nil)}, nil
	case why != "":
		return refuse(why)
	}
	schema, err := registry.CompileBrokerSchema(prop.Action+"-args", prop.ArgsSchema)
	if err != nil {
		return refuse("the daemon schema does not compile")
	}
	recent, err := e.recentCloseKinds(ctx, task.ProjectID, prop.Action, now)
	if err != nil {
		return nil, err
	}
	var rows []*persistence.BrokerAction
	inFile := map[string]bool{}
	for i, raw := range items {
		invalid := func(why string) {
			e.logger.Warn().Str("task_id", task.ID).Int("item", i).Str("reason", why).Msg("broker actions: close item invalid")
			rows = append(rows, row(fmt.Sprintf("%s_invalid_%d", prop.Action, i), persistence.BrokerActionProposalInvalid, nil))
		}
		canon, it, why := e.checkCloseItem(task.ProjectID, p, prop.Action, schema, raw)
		if why != "" {
			invalid(why)
			continue
		}
		kind := closeItemKind(prop.Action, it.Repo, it.Issue)
		if inFile[kind] {
			invalid("the same issue twice in one batch")
			continue
		}
		inFile[kind] = true
		if first, ok := recent[kind]; ok {
			// The 4-week wait (Phase 2b item 4): a terminal row of the same
			// kind, carrying the item, so later scans count it too.
			e.logger.Info().Str("task_id", task.ID).Str("kind", kind).Time("first_proposed", first).
				Msg("broker actions: close item skipped: proposed within the last 4 weeks")
			rows = append(rows, row(kind, persistence.BrokerActionProposalInvalid, canon))
			continue
		}
		rows = append(rows, row(kind, persistence.BrokerActionStaged, canon))
	}
	return rows, nil
}

// recentCloseKinds maps each per-item kind of action created in the last 4
// weeks in the project, of any status, to its earliest creation time. It
// reads by kind prefix and age, newest first (ListKindPrefixSince), so a
// project's long history cannot crowd recent rows off the page. The
// invalid_<i> and bare refusal kinds match no item, so they are left out.
func (e *Executor) recentCloseKinds(ctx context.Context, projectID, action string, now time.Time) (map[string]time.Time, error) {
	prefix := action + "_"
	rows, err := e.brokerActions.ListKindPrefixSince(ctx, projectID, prefix, now.Add(-closeProposalWait), closeRecentLimit)
	if err != nil {
		return nil, fmt.Errorf("list recent close rows: %w", err)
	}
	out := map[string]time.Time{}
	for _, r := range rows {
		if r == nil || strings.HasPrefix(r.ActionKind, prefix+"invalid_") {
			continue
		}
		if t, ok := out[r.ActionKind]; !ok || r.CreatedAt.Before(t) {
			out[r.ActionKind] = r.CreatedAt
		}
	}
	return out, nil
}

// readCloseBatch reads the batch file and returns its items; missing when the
// agent wrote none, or why the whole file is refused (over max_args_bytes,
// not an {action, items} document, more items than the cap).
func (e *Executor) readCloseBatch(ctx context.Context, prop registry.BrokerProposal, arts []*persistence.Artifact,
	maxItems int) (items []json.RawMessage, missing bool, why string, err error) {
	art := newestOutputNamed(arts, prop.Output)
	if art == nil {
		return nil, true, "", nil
	}
	body, err := e.readArtifactCapped(ctx, art, prop.EffectiveMaxArgsBytes())
	switch {
	case errors.Is(err, errProposalOversize):
		return nil, false, "the batch file is over max_args_bytes", nil
	case err != nil:
		return nil, false, "", fmt.Errorf("read proposal %s: %w", art.Name, err)
	}
	var doc struct {
		Action string            `json:"action"`
		Items  []json.RawMessage `json:"items"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || doc.Action != prop.Action {
		return nil, false, "not a {action, items} document for " + prop.Action, nil
	}
	// Strict (review bf50): nothing may follow the document, and a document
	// with no items is refused visibly rather than staging nothing silently.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false, "content follows the {action, items} document", nil
	}
	if len(doc.Items) == 0 {
		return nil, false, "the batch has no items", nil
	}
	if len(doc.Items) > maxItems {
		return nil, false, fmt.Sprintf("%d items is over forge.issues.max_close_proposals_per_run (%d)", len(doc.Items), maxItems), nil
	}
	return doc.Items, false, "", nil
}

// checkCloseItem canonicalises one batch item and runs the daemon's checks:
// the schema, the repo scope, the duplicate pairing, the comment and the
// proposal secret scan. It returns the canonical item, or why it is invalid.
func (e *Executor) checkCloseItem(projectID string, p *registry.Project, action string, schema interface{ Validate(any) error },
	raw json.RawMessage) ([]byte, closeItem, string) {
	var it closeItem
	canon, err := approval.Canonical(raw)
	if err != nil {
		return nil, it, "not canonicalisable JSON"
	}
	var v any
	vd := json.NewDecoder(bytes.NewReader(canon))
	vd.UseNumber()
	if err := vd.Decode(&v); err != nil || schema.Validate(v) != nil {
		return nil, it, "fails the daemon schema"
	}
	if err := json.Unmarshal(canon, &it); err != nil {
		return nil, it, "does not decode"
	}
	switch {
	case !p.ForgeIssueRepoAllowed(it.Repo):
		return nil, it, "repo outside the project's forge scope"
	case it.Reason == "duplicate" && (it.DuplicateOf < 1 || it.DuplicateOf == it.Issue):
		return nil, it, "a duplicate needs duplicate_of, a different issue"
	case strings.TrimSpace(it.Comment) == "":
		return nil, it, "empty comment"
	case outputguard.ScanWithProvenance(it.Comment, outputguard.ProvenanceThirdParty).HasFinding():
		return nil, it, "comment failed the output safety scan"
	}
	if why := e.agentArgsRefusal(projectID, action, canon); why != "" {
		return nil, it, why
	}
	return canon, it, ""
}

// closeRecentLimit bounds the 4-week scan: four weekly runs of at most
// MaxGroomingCap rows each, with room for their skip rows.
const closeRecentLimit = 8 * registry.MaxGroomingCap
