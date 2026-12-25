package giftest

import (
	"context"
	"sync/atomic"
)

// CancelAfter returns a context that is canceled once Err has been called n times, to
// stop code that polls Err at an exact point. Its Done channel is never closed.
func CancelAfter(n int) context.Context {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(n))
	return c
}

type countdown struct {
	context.Context //nolint:containedctx // it is one

	left atomic.Int64
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}
