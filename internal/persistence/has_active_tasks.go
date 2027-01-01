package persistence

import "context"

// HasActiveTasks reports whether a restart is unsafe: any RUNNING or
// LEASED task. A nil repo reports false, nil. Single home for the check
// formerly duplicated in internal/api and internal/service (#1615).
func HasActiveTasks(ctx context.Context, repo TaskRepository) (bool, error) {
	if repo == nil {
		return false, nil
	}
	sRunning := TaskStatusRunning
	nRunning, err := repo.Count(ctx, TaskFilter{Status: &sRunning})
	if err != nil {
		return false, err
	}
	if nRunning > 0 {
		return true, nil
	}
	sLeased := TaskStatusLeased
	nLeased, err := repo.Count(ctx, TaskFilter{Status: &sLeased})
	if err != nil {
		return false, err
	}
	return nLeased > 0, nil
}
