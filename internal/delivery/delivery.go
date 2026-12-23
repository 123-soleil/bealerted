// Package delivery sends what waits in a queue, and tries again when the server is
// not available.
package delivery

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

const (
	// After a failure, the wait doubles from the first to the last value.
	firstRetry = time.Second
	lastRetry  = 30 * time.Second
	// stopTimeout limits how long the last items delay the end of the program.
	stopTimeout = 5 * time.Second
)

// Loop sends the content of a queue.
type Loop struct {
	// What names the items in the logs, such as alerts.
	What string
	Log  *slog.Logger
	// Send sends a part of the queue. It returns false if the queue is empty, and
	// an error if the same items must be sent again.
	Send func(ctx context.Context) (bool, error)

	wake chan struct{}
}

// New returns a loop that is not started.
func New(what string, log *slog.Logger, send func(ctx context.Context) (bool, error)) *Loop {
	return &Loop{What: what, Log: log, Send: send, wake: make(chan struct{}, 1)}
}

// Wake tells that the queue is not empty. It never waits.
func (l *Loop) Wake() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Run sends the items until the context is done, then tries once to send those
// that remain.
func (l *Loop) Run(ctx context.Context) {
	wait := firstRetry
	failing := false
	for {
		sent, err := l.Send(ctx)
		switch {
		case sent:
			if failing {
				l.Log.Info(l.What + " are sent again")
			}
			failing, wait = false, firstRetry
		case ctx.Err() != nil:
			l.flush()
			return
		case err != nil:
			l.Log.Error(l.What+" not sent, they will be sent again", "error", err, "retry_in", wait)
			failing = true
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
			wait = min(2*wait, lastRetry)
		default:
			select {
			case <-l.wake:
			case <-ctx.Done():
			}
		}
	}
}

// flush sends the remaining items before the program stops.
func (l *Loop) flush() {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	for {
		sent, err := l.Send(ctx)
		if err != nil {
			l.Log.Error("the last "+l.What+" are not sent", "error", err)
			return
		}
		if !sent {
			return
		}
	}
}

// Temporary tells whether a request that got this HTTP status may succeed later.
func Temporary(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
}
