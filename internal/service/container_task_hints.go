package service

import (
	"context"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
)

// chatTaskHints stores what adjust_task passes to a task, through the function
// that REST and the mission page use (GitHub #1818).
type chatTaskHints struct {
	hints persistence.ExecutionHintRepository
	tasks persistence.TaskRepository
	log   zerolog.Logger
}

var _ dispatcher.TaskHints = chatTaskHints{}

func (h chatTaskHints) Store(ctx context.Context, task *persistence.Task, text, by string) (string, error) {
	// No registry: the "model: fallback" keyword changes which model runs, which
	// a chat may not do.
	hint, err := api.StoreTaskHint(ctx, h.hints, nil, h.tasks, h.log, task, &persistence.ExecutionHint{Content: text, CreatedBy: by})
	if err != nil {
		return "", err
	}
	return hint.ID, nil
}

func (h chatTaskHints) Pending(ctx context.Context, taskID string) ([]*persistence.ExecutionHint, error) {
	return h.hints.ListPendingForTask(ctx, taskID)
}
