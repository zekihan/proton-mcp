// Package limits bounds how much memory reading mail can need at one time.
package limits

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"
)

const (
	// HeapBytes is the memory the garbage collector aims to stay within.
	HeapBytes = 384 << 20
	// WorkTime is how long one exclusive piece of work may take.
	WorkTime = 30 * time.Second

	largeMail   = 5 << 20
	waitTime    = 30 * time.Second
	sharedSlots = 2
)

var (
	ErrBusy    = errors.New("another document is being read, try again later")
	ErrTimeout = errors.New("reading took longer than 30 seconds, try again later")

	errPanic = errors.New("reader failed")
)

// The slots are shared by the whole process because its memory is.
var (
	exclusive = make(chan struct{}, 1)
	shared    = make(chan struct{}, sharedSlots)
)

type exclusiveKey struct{}

// Exclusive runs work that can need much memory, one at a time and for at most WorkTime.
// Work that outlives its time keeps the slot until it ends, because it keeps its memory too.
func Exclusive[T any](ctx context.Context, work func(context.Context) (T, error)) (T, error) {
	var none T

	if ctx.Value(exclusiveKey{}) != nil {
		return work(ctx)
	}

	err := acquire(ctx, exclusive)
	if err != nil {
		return none, err
	}

	type outcome struct {
		value T
		err   error
	}

	done := make(chan outcome, 1)
	workCtx, cancel := context.WithTimeout(
		context.WithValue(ctx, exclusiveKey{}, true), WorkTime,
	)
	defer cancel()

	go func() {
		defer func() { <-exclusive }()
		defer debug.FreeOSMemory()
		defer func() {
			// Decoders can panic on a crafted file, which must not end the server.
			if recover() != nil {
				slog.ErrorContext(ctx, "Reading a document panicked")
				done <- outcome{err: errPanic}
			}
		}()

		value, workErr := work(workCtx)
		done <- outcome{value: value, err: workErr}
	}()

	select {
	case result := <-done:
		if result.err != nil && workCtx.Err() != nil {
			return none, ErrTimeout
		}

		return result.value, result.err
	case <-workCtx.Done():
		return none, ErrTimeout
	}
}

// Shared runs work on ordinary mail beside other such work.
func Shared[T any](ctx context.Context, work func(context.Context) (T, error)) (T, error) {
	if ctx.Value(exclusiveKey{}) != nil {
		return work(ctx)
	}

	err := acquire(ctx, shared)
	if err != nil {
		var none T

		return none, err
	}

	defer func() { <-shared }()

	return work(ctx)
}

// BySize runs work on mail of this size, alone when it is large.
func BySize[T any](
	ctx context.Context, size int64, work func(context.Context) (T, error),
) (T, error) {
	if size > largeMail {
		return Exclusive(ctx, work)
	}

	return Shared(ctx, work)
}

func acquire(ctx context.Context, slots chan struct{}) error {
	wait := time.NewTimer(waitTime)
	defer wait.Stop()

	select {
	case slots <- struct{}{}:
		return nil
	case <-wait.C:
		return ErrBusy
	case <-ctx.Done():
		return ErrBusy
	}
}
