package lzwopt

import (
	"context"
	"errors"
	"testing"
)

func TestEncodeCanceled(t *testing.T) {
	data := make([]byte, 20000)
	for i := range data {
		data[i] = byte(i * i % 61)
	}
	for _, workers := range []int{0, 1, 4} {
		var w *Workers
		if workers > 0 {
			w = NewWorkers(workers)
		}
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		opts := DefaultOptions()
		opts.Progress = func(int, int) {
			if calls++; calls == 5 {
				cancel()
			}
		}
		if _, err := w.Encode(ctx, data, 6, opts); !errors.Is(err, context.Canceled) {
			t.Errorf("%d workers: got %v, want context.Canceled", workers, err)
		}
		if calls != 5 {
			t.Errorf("%d workers: %d blocks were searched, want it to stop after 5", workers, calls)
		}
		if w != nil && len(w.tokens) != 0 {
			t.Errorf("%d workers: %d are still in use", workers, len(w.tokens))
		}
	}
}

// Encode must not wait for a worker once ctx is done.
func TestEncodeCanceledWhileWaiting(t *testing.T) {
	w := NewWorkers(1)
	if err := w.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.Encode(ctx, []byte{0, 1, 2, 3}, 2, DefaultOptions()); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
}
