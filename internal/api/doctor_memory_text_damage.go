package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"vornik.io/vornik/internal/memory"
)

// memoryTextDamageBudget is how long the doctor's 30-second request waits for a
// sweep; memoryTextDamageLimit ends one that hangs. Measured 2026-12-28 on
// 483,639 chunks (710 MB): 1.9 s from the cache, 9.5 s from the disk
// (memory-ingest-paths.md §8.2e).
const (
	memoryTextDamageBudget = 10 * time.Second
	memoryTextDamageLimit  = 5 * time.Minute
)

// memoryTextDamageSweeps runs one sweep at a time and keeps the last complete
// one. A sweep that outlasts the doctor's budget goes on, so a large memory gets
// a verdict too (GitHub #1595).
type memoryTextDamageSweeps struct {
	budget time.Duration
	read   func(context.Context) (memory.TextDamageScan, error)

	mu      sync.Mutex
	running chan struct{} // closed when the sweep ends; nil when none runs
	last    memory.TextDamageScan
	lastAt  time.Time // zero: no sweep has finished since the daemon's start
	lastErr error
}

// verdict joins the running sweep or starts one, and waits for it up to budget.
func (s *memoryTextDamageSweeps) verdict(ctx context.Context) DoctorCheck {
	s.mu.Lock()
	done := s.running
	if done == nil {
		done = make(chan struct{})
		s.running = done
		go s.sweep(context.WithoutCancel(ctx), done)
	}
	s.mu.Unlock()

	wait := time.NewTimer(s.budget)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	case <-ctx.Done():
	}
	return s.conclude(done)
}

// conclude is the verdict once the wait is over, whether or not the sweep that
// closes done has ended.
func (s *memoryTextDamageSweeps) conclude(done <-chan struct{}) DoctorCheck {
	const name = "memory_text_damage"
	s.mu.Lock()
	defer s.mu.Unlock()
	// Asked under the lock, where a sweep ends: it may end just as the wait does.
	finished := false
	select {
	case <-done:
		finished = true
	default:
	}
	switch {
	case finished && errors.Is(s.lastErr, memory.ErrChunksNotCounted):
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: s.lastErr.Error()}
	case finished && s.lastErr != nil:
		return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf("the sweep failed: %v", s.lastErr)}
	case finished:
		return evaluateMemoryTextDamage(s.last)
	case s.lastAt.IsZero():
		// Not OK: what was not read to the end was not examined.
		return DoctorCheck{Name: name, Status: "WARNING",
			Message: "no verdict yet: the first sweep since the daemon's start is not finished. It goes on in the background; run the doctor again in a minute"}
	}
	c := evaluateMemoryTextDamage(s.last)
	c.Message += fmt.Sprintf(" (complete sweep of %s UTC; a newer one is running)", s.lastAt.UTC().Format("2006-01-02 15:04"))
	return c
}

func (s *memoryTextDamageSweeps) sweep(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, memoryTextDamageLimit)
	defer cancel()
	scan, err := s.read(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastErr = err
	if err == nil {
		s.last, s.lastAt = scan, time.Now()
	}
	s.running = nil
	close(done)
}

// checkMemoryTextDamage is the operator sweep for GitHub #389: chunks whose
// stored text holds C0 control bytes (other than TAB, LF, CR, FF) or invalid
// UTF-8 — the signature of an upload damaged before it was stored.
func (h *DoctorHandlers) checkMemoryTextDamage(ctx context.Context) DoctorCheck {
	if h.db == nil {
		return DoctorCheck{Name: "memory_text_damage", Status: "SKIPPED", Message: "no database; cannot sweep memory chunks"}
	}
	h.textDamageOnce.Do(func() {
		h.textDamage = &memoryTextDamageSweeps{budget: memoryTextDamageBudget, read: func(ctx context.Context) (memory.TextDamageScan, error) {
			return memory.SweepTextDamage(ctx, h.db)
		}}
	})
	return h.textDamage.verdict(ctx)
}

// evaluateMemoryTextDamage turns a sweep into a verdict. Split from the query
// so the contract is testable without a database.
func evaluateMemoryTextDamage(s memory.TextDamageScan) DoctorCheck {
	const name = "memory_text_damage"
	if s.Examined == 0 {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "0 chunks in project_memory_chunks; nothing to examine"}
	}
	summary := fmt.Sprintf("%d of %d chunks examined hold damaged text (%d live, %d refuted or not published); %d carry U+FFFD, the chunker's repair mark (information, not counted as damage)",
		s.Damaged, s.Examined, s.Live, s.Damaged-s.Live, s.FFFD)
	if s.Live == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: summary}
	}
	items := append([]string{}, s.LiveIDs...)
	if s.Live > len(s.LiveIDs) {
		items = append(items, fmt.Sprintf("… and %d more", s.Live-len(s.LiveIDs)))
	}
	items = append(items, "Refute each by id (memory_correct with chunk_ids); the text came from a damaged upload (memory-ingest-paths.md §8). Re-send the source with a tool-encoded upload.")
	return DoctorCheck{Name: name, Status: "WARNING", Message: summary, Items: items}
}
