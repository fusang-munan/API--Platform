package lifecycle

import "context"

type drainKey struct{}
type forceKey struct{}

// WithDrain exposes shutdown signals without canceling work during the grace period.
func WithDrain(ctx, draining, forced context.Context) context.Context {
	ctx = context.WithValue(ctx, drainKey{}, draining)
	return context.WithValue(ctx, forceKey{}, forced.Done())
}

func Draining(ctx context.Context) context.Context {
	if draining, ok := ctx.Value(drainKey{}).(context.Context); ok {
		return draining
	}
	return context.Background()
}

func Forced(ctx context.Context) <-chan struct{} {
	done, _ := ctx.Value(forceKey{}).(<-chan struct{})
	return done
}
