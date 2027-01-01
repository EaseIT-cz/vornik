package telegram

import "context"

// /health says in plain words what works and what needs a person (GitHub #240;
// telegram-task-control-cluster design, "Amendment 2026-12-25 (#240)").

const (
	healthAdminsOnly = "Only an administrator can ask for this, in a private chat with me that is linked to their Vornik account. To link it, make a link code under My account in the console."
	healthBusy       = "A check is running already. Please ask again in half a minute."
)

// SetHealthReport wires the text /health answers with; it must be fit for a
// chat: no secret, path, address or error text.
func (b *Bot) SetHealthReport(report func(context.Context) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.healthReport = report
}

func (b *Bot) handleHealthCmd(ctx context.Context, chatID, userID int64) error {
	if !b.OperatorView(ctx, missionPerson(chatID, userID)) {
		return b.sendMessage(ctx, chatID, healthAdminsOnly)
	}
	b.mu.RLock()
	report := b.healthReport
	b.mu.RUnlock()
	if report == nil {
		return b.sendMessage(ctx, chatID, "The health check is not available on this installation.")
	}
	if !b.healthRuns.CompareAndSwap(false, true) {
		return b.sendMessage(ctx, chatID, healthBusy)
	}
	err := b.sendMessage(ctx, chatID, "I am checking. This can take half a minute.")
	// Apart from the loop that reads the updates: the checks take up to 30 s.
	go b.sendHealth(context.WithoutCancel(ctx), chatID, report)
	return err
}

func (b *Bot) sendHealth(ctx context.Context, chatID int64, report func(context.Context) string) {
	defer b.healthRuns.Store(false)
	text := "The check itself failed. The daemon's log says why."
	b.survive("/health", func() { text = report(ctx) })
	if err := b.sendMessage(ctx, chatID, text); err != nil {
		b.logger.Warn().Err(err).Msg("/health: the answer could not be sent")
	}
}

// survive runs do on a goroutine of the bot, where a panic would end the daemon.
func (b *Bot) survive(what string, do func()) {
	defer func() {
		if p := recover(); p != nil {
			b.logger.Error().Interface("panic", p).Str("command", what).Msg("telegram: a command panicked")
		}
	}()
	do()
}
