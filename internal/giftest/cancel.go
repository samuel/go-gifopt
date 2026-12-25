package giftest

import "context"

// CancelAfter returns a context that is canceled once Err has been called n times, to
// stop code that polls Err at an exact point. Its Done channel is never closed, and it is
// not safe for concurrent use.
func CancelAfter(n int) context.Context {
	return &countdown{Context: context.Background(), left: n}
}

type countdown struct {
	context.Context //nolint:containedctx // it is one

	left int
}

func (c *countdown) Err() error {
	if c.left <= 0 {
		return context.Canceled
	}
	c.left--
	return nil
}
