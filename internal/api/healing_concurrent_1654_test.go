package api

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/configassist"
	"vornik.io/vornik/internal/persistence"
)

// blockingHealingAssistant blocks in ProposeForHealing until released.
type blockingHealingAssistant struct {
	proposal *persistence.ControlPlaneProposal
	entered  chan struct{}
	release  chan struct{}
	calls    atomic.Int32
}

func (a *blockingHealingAssistant) ProposeForHealing(_ context.Context, _ configassist.HealingRequest) (*persistence.ControlPlaneProposal, error) {
	if a.calls.Add(1) == 1 {
		close(a.entered)
	}
	<-a.release
	return a.proposal, nil
}

// GitHub #1654: concurrent generation for one trigger files one proposal.
func TestGenerateHealingCandidateForTrigger_ConcurrentOneProposal(t *testing.T) {
	repo := newAPIStubHealingTriggerRepo()
	_ = repo.Insert(context.Background(), apiOpenTrigger("t-1"))
	s := NewServer(WithHealingTriggerRepository(repo))
	rows := &recordingWorkflowProposals{}
	s.workflowProposals = rows
	assistant := &blockingHealingAssistant{
		proposal: assistantHealingProposal(t, "wf-a", "---\nworkflowId: wf-a\n---\n# healed\n"),
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	s.SetHealingAssistant(assistant)

	var wg sync.WaitGroup
	results := make(chan error, 2)
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			_, err := s.GenerateHealingCandidateForTrigger(context.Background(), "t-1")
			results <- err
		}()
	}
	<-assistant.entered
	// Time for the second call to reach the model too, as it did before the fix.
	for end := time.Now().Add(200 * time.Millisecond); assistant.calls.Load() < 2 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	close(assistant.release)
	wg.Wait()
	close(results)
	errs := 0
	for err := range results {
		if err != nil {
			errs++
		}
	}
	if len(rows.rows) != 1 {
		t.Fatalf("proposals filed = %d, want exactly 1", len(rows.rows))
	}
	if errs != 1 {
		t.Fatalf("errors = %d, want exactly 1 (the losing caller)", errs)
	}
	if assistant.calls.Load() != 1 {
		t.Fatalf("assistant calls = %d, want 1", assistant.calls.Load())
	}
}
