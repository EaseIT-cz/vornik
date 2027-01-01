package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// recordTimeout bounds the write of an audit row at the end of a run.
const recordTimeout = 30 * time.Second

// untilStopped is the context of a long command that writes as it goes: no time
// limit, cancelled when somebody asks the command to stop (GitHub #1451).
//
//   - After the first Ctrl-C the default handling is back, so a second one ends
//     the process at once.
//   - TERM and HUP stay caught: a lost terminal can send HUP twice, and the
//     second must not end the process before it wrote its audit row.
//   - PIPE is ignored: a closed output (`| head`) must not end it either. The
//     run goes on, and printing the report fails.
//
// A signal the parent told us to ignore (HUP under nohup) stays ignored.
func untilStopped() (context.Context, context.CancelFunc) {
	signal.Ignore(syscall.SIGPIPE)
	interrupted, stopInterrupt := cancelledBy(context.Background(), os.Interrupt)
	context.AfterFunc(interrupted, stopInterrupt)
	ctx, stop := cancelledBy(interrupted, syscall.SIGTERM, syscall.SIGHUP)
	return ctx, func() { stop(); stopInterrupt() }
}

func cancelledBy(parent context.Context, all ...os.Signal) (context.Context, context.CancelFunc) {
	var sigs []os.Signal
	for _, s := range all {
		if !signal.Ignored(s) {
			sigs = append(sigs, s)
		}
	}
	if len(sigs) == 0 { // NotifyContext without a signal means every signal
		return context.WithCancel(parent)
	}
	return signal.NotifyContext(parent, sigs...)
}

// recordContext is for writing down what a run did. The run's own context may
// be the reason it ended.
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
}
