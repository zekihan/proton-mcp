package limits

import (
	"context"
	"errors"
	"testing"
)

func TestExclusiveSurvivesPanicAndCancel(t *testing.T) {
	_, err := Exclusive(t.Context(), func(context.Context) (int, error) { panic("crafted file") })
	if !errors.Is(err, errPanic) {
		t.Fatalf("error = %v, want %v", err, errPanic)
	}

	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	_, err = Exclusive(ctx, func(context.Context) (int, error) {
		cancel()
		<-release

		return 1, nil
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("error = %v, want %v", err, ErrTimeout)
	}

	// The abandoned work still holds the slot.
	busy, stop := context.WithCancel(t.Context())
	stop()
	_, err = Exclusive(busy, func(context.Context) (int, error) { return 1, nil })
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("error = %v, want %v", err, ErrBusy)
	}

	close(release)

	value, err := Exclusive(t.Context(), func(ctx context.Context) (int, error) {
		return Exclusive(ctx, func(ctx context.Context) (int, error) {
			return Shared(ctx, func(context.Context) (int, error) { return 2, nil })
		})
	})
	if err != nil || value != 2 {
		t.Fatalf("got %d, error %v", value, err)
	}
}
