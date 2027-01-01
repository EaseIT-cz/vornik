package service

import (
	"context"

	"vornik.io/vornik/internal/conversation/a2a"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// a2aPushNotifier builds the A2A webhook push notifier (pushNotificationConfig
// follow-up). Returns nil when the config repo isn't wired — without stored
// configs there's nothing to push, and the agent card won't advertise push.
// The same instance implements both executor.CompletionNotifier (terminal
// states) and executor.SteeringNotifier (AWAITING_INPUT) so it slots into the
// existing notifier multiplexers.
func (c *Container) a2aPushNotifier() *a2a.PushNotifier {
	if c == nil || c.repos == nil || c.repos.A2APushConfigs == nil {
		return nil
	}
	return a2a.NewPushNotifier(c.repos.A2APushConfigs, c.Logger.With().Str("component", "a2a-push").Logger())
}

// steeringMux fans a steering notification out to every wired sink (the
// chat/DM notifier, the operator alert, the A2A push notifier, the Telegram
// forum topic, the companion push loop). Sinks run inline on the executor's
// goroutine, so none may wait long: the companion pusher only kicks, and the
// topic sends its text within 30 seconds and leaves the files to the
// background.
type steeringMux struct {
	sinks []executor.SteeringNotifier
}

func (m *steeringMux) NotifySteeringRequired(ctx context.Context, task *persistence.Task, state string) {
	if m == nil {
		return
	}
	for _, s := range m.sinks {
		s.NotifySteeringRequired(ctx, task, state)
	}
}

// combinedSteeringNotifier merges the chat/DM steering notifier with the A2A
// push notifier. Returns a single executor.SteeringNotifier (the lone sink
// directly when only one is wired, the mux when both are).
func (c *Container) combinedSteeringNotifier() executor.SteeringNotifier {
	sinks := []executor.SteeringNotifier{}
	if s := c.steeringNotifier(); s != nil {
		sinks = append(sinks, s)
	}
	if o := c.operatorAlertNotifier(); o != nil {
		sinks = append(sinks, o)
	}
	if p := c.a2aPushNotifier(); p != nil {
		sinks = append(sinks, p)
	}
	if c.Config != nil && c.Config.Telegram.ForumChatID != 0 {
		sinks = append(sinks, telegramTopicSteeringSink{c: c})
	}
	// Always: the pusher and its repositories are final only in startWork,
	// after this runs, so the sink decides at call time (#1114).
	sinks = append(sinks, companionPushSteeringSink{c: c})
	switch len(sinks) {
	case 0:
		return nil
	case 1:
		return sinks[0]
	default:
		return &steeringMux{sinks: sinks}
	}
}

// telegramTopicSteeringSink posts a question to the task's Telegram forum
// topic (GitHub #1250). The bot is built after the executor takes its
// steering notifier, so the sink reads c.TelegramBot at call time; a nil bot
// is a no-op.
type telegramTopicSteeringSink struct{ c *Container }

func (s telegramTopicSteeringSink) NotifySteeringRequired(ctx context.Context, task *persistence.Task, state string) {
	s.c.TelegramBot.NotifySteeringRequired(ctx, task, state)
}

// companionPushSteeringSink kicks the companion push loop when a task starts
// waiting on its client (#1114 part 1; push design, amendment 2026-12-15).
// The loop is built in startBrokerLoops, after the executor takes its
// steering notifier, so the sink reads c.companionPusher at call time, as the
// broker closures do; a nil pusher's kick is a no-op.
type companionPushSteeringSink struct{ c *Container }

func (s companionPushSteeringSink) NotifySteeringRequired(ctx context.Context, task *persistence.Task, state string) {
	s.c.companionPusher.NotifySteeringRequired(ctx, task, state)
}
