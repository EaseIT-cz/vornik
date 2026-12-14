package agentbench

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// DeciderCandidate is one attempt's stored candidate patch in a round.
type DeciderCandidate struct {
	Branch    string `json:"branch"`
	Model     string `json:"model,omitempty"`
	TaskID    string `json:"taskId"`
	PatchPath string `json:"patchPath"`
}

// DeciderRound is one fan-out round of an attempts arm (benchmark design
// §12.54.1): the attempts' candidates and the decision that chose among them.
type DeciderRound struct {
	ParentTaskID string             `json:"parentTaskId"`
	Round        int                `json:"round"`
	DecisionPath string             `json:"decisionPath"`
	Candidates   []DeciderCandidate `json:"candidates"`
}

// DeciderRounds reads, for the tasks that ran the given executions, every
// decision round in order. A round's candidates are the attempt children
// created after the previous round's decision and before this one; each
// child contributes its newest stored candidate-<date>-<id>.patch (the
// declared candidate, never a sibling such as candidate-notes-...).
//
// Timestamps are scanned as the driver's own values and passed back as
// query parameters, so the comparison is the database's, on both drivers.
func (s *SQLTraceStore) DeciderRounds(ctx context.Context, executionIDs []string) ([]DeciderRound, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("trace store has no database")
	}
	parents, err := s.executionTasks(ctx, executionIDs)
	if err != nil {
		return nil, err
	}
	var out []DeciderRound
	for _, parent := range parents {
		rounds, err := s.parentRounds(ctx, parent)
		if err != nil {
			return nil, err
		}
		out = append(out, rounds...)
	}
	return out, nil
}

func (s *SQLTraceStore) executionTasks(ctx context.Context, executionIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var parents []string
	for _, id := range executionIDs {
		var task string
		err := s.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT task_id FROM executions WHERE id = %s`, s.Dialect.arg(1)), id).Scan(&task)
		if err != nil {
			return nil, fmt.Errorf("read the task of execution %s: %w", id, err)
		}
		if !seen[task] {
			seen[task] = true
			parents = append(parents, task)
		}
	}
	return parents, nil
}

type decisionRow struct {
	path    string
	created any
}

func (s *SQLTraceStore) parentRounds(ctx context.Context, parent string) ([]DeciderRound, error) {
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf(`
		SELECT storage_path, created_at FROM artifacts
		 WHERE task_id = %s AND name LIKE 'decision-%%'
		 ORDER BY created_at`, s.Dialect.arg(1)), parent)
	if err != nil {
		return nil, fmt.Errorf("read the decisions of %s: %w", parent, err)
	}
	var decisions []decisionRow
	for rows.Next() {
		var d decisionRow
		if err := rows.Scan(&d.path, &d.created); err != nil {
			_ = rows.Close()
			return nil, err
		}
		decisions = append(decisions, d)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]DeciderRound, 0, len(decisions))
	for i, d := range decisions {
		var after any
		if i > 0 {
			after = decisions[i-1].created
		}
		cands, err := s.roundCandidates(ctx, parent, after, d.created)
		if err != nil {
			return nil, err
		}
		out = append(out, DeciderRound{ParentTaskID: parent, Round: i + 1, DecisionPath: d.path, Candidates: cands})
	}
	return out, nil
}

// roundCandidates lists the attempt children created in (after, before),
// after == nil meaning from the start, ordered by branch id.
func (s *SQLTraceStore) roundCandidates(ctx context.Context, parent string, after, before any) ([]DeciderCandidate, error) {
	q := fmt.Sprintf(`SELECT id, payload FROM tasks WHERE parent_task_id = %s AND created_at < %s`, s.Dialect.arg(1), s.Dialect.arg(2))
	args := []any{parent, before}
	if after != nil {
		q += fmt.Sprintf(` AND created_at > %s`, s.Dialect.arg(3))
		args = append(args, after)
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("read the attempts of %s: %w", parent, err)
	}
	type child struct{ id, payload string }
	var children []child
	for rows.Next() {
		var c child
		if err := rows.Scan(&c.id, &c.payload); err != nil {
			_ = rows.Close()
			return nil, err
		}
		children = append(children, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []DeciderCandidate
	for _, c := range children {
		path, err := s.childCandidatePath(ctx, c.id)
		if err != nil {
			return nil, err
		}
		if path == "" {
			continue // the attempt stored no candidate (it failed); the decision records it as such
		}
		var p struct {
			BranchID string `json:"branch_id"`
			Context  struct {
				TaskModel string `json:"task_model"`
			} `json:"context"`
		}
		_ = json.Unmarshal([]byte(c.payload), &p)
		out = append(out, DeciderCandidate{Branch: p.BranchID, Model: p.Context.TaskModel, TaskID: c.id, PatchPath: path})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Branch < out[j].Branch })
	return out, nil
}

// childCandidatePath is the child's newest stored candidate patch: a name of
// the form candidate-<YYYYMMDD>-<id>.patch, "" when there is none.
func (s *SQLTraceStore) childCandidatePath(ctx context.Context, taskID string) (string, error) {
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf(`
		SELECT name, storage_path FROM artifacts
		 WHERE task_id = %s AND name LIKE 'candidate-%%'
		 ORDER BY created_at DESC`, s.Dialect.arg(1)), taskID)
	if err != nil {
		return "", fmt.Errorf("read the candidate of %s: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, path string
		if err := rows.Scan(&name, &path); err != nil {
			return "", err
		}
		if isHarvestedCandidate(name) {
			return path, nil
		}
	}
	return "", rows.Err()
}

// isHarvestedCandidate matches candidate-<8 digits>-<id>.patch exactly.
func isHarvestedCandidate(name string) bool {
	rest, ok := strings.CutPrefix(name, "candidate-")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, ".patch")
	if !ok {
		return false
	}
	date, id, ok := strings.Cut(rest, "-")
	if !ok || len(date) != 8 || id == "" || strings.Contains(id, "-") {
		return false
	}
	for _, r := range date {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
