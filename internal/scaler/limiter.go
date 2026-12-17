package scaler

import "context"

// StartLimiter bounds the number of runner starts in flight. Pools share one limiter.
type StartLimiter struct {
	slots chan struct{}
}

// NewStartLimiter returns a limiter allowing n concurrent starts.
func NewStartLimiter(n int) *StartLimiter {
	return &StartLimiter{slots: make(chan struct{}, n)}
}

func (l *StartLimiter) acquire(ctx context.Context) error {
	select {
	case l.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *StartLimiter) release() {
	<-l.slots
}
