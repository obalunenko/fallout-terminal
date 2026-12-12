package player

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
)

func TestPresentationUplinkLimitDefaults(t *testing.T) {
	require.Equal(t, 120, PresentationIntentRatePerSecond)
	require.Equal(t, 32, PresentationIntentRateBurst)
	require.Equal(t, 30*time.Second, PresentationUplinkIdleLifetime)
	require.Equal(t, 5*time.Minute, PresentationUplinkMaximumLifetime)
	require.Equal(t, 32, MaximumConcurrentPresentationUplinks)
}

func TestPresentationUplinkLifetimeEndsAtIdleOrMaximum(t *testing.T) {
	for _, test := range []struct {
		name    string
		idle    time.Duration
		maximum time.Duration
		want    error
	}{
		{name: "idle", idle: 10 * time.Millisecond, maximum: time.Second, want: errPresentationUplinkIdleTimeout},
		{name: "maximum", idle: time.Second, maximum: 10 * time.Millisecond, want: errPresentationUplinkMaxLifetime},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, lifetime := newPresentationUplinkLifetime(t.Context(), test.idle, test.maximum)
			t.Cleanup(func() { _ = lifetime.Stop(ctx) })
			require.Eventually(t, func() bool { return ctx.Err() != nil }, time.Second, time.Millisecond)
			require.ErrorIs(t, context.Cause(ctx), test.want)
			require.ErrorIs(t, lifetime.Stop(ctx), test.want)
		})
	}
}

func TestPresentationUplinkTouchPostponesOnlyIdleExpiry(t *testing.T) {
	ctx, lifetime := newPresentationUplinkLifetime(t.Context(), 30*time.Millisecond, 80*time.Millisecond)
	t.Cleanup(func() { _ = lifetime.Stop(ctx) })
	for range 4 {
		presentationUplinkLifetimeFrom(ctx).Touch()
		time.Sleep(10 * time.Millisecond)
	}
	require.NoError(t, ctx.Err(), "touches must keep the idle expiry open")
	stopTouching := make(chan struct{})
	t.Cleanup(func() { close(stopTouching) })
	go func() {
		for {
			select {
			case <-stopTouching:
				return
			case <-time.After(5 * time.Millisecond):
				presentationUplinkLifetimeFrom(ctx).Touch()
			}
		}
	}()
	require.Eventually(t, func() bool { return ctx.Err() != nil }, time.Second, time.Millisecond)
	require.ErrorIs(t, context.Cause(ctx), errPresentationUplinkMaxLifetime)
}

func TestPresentationUplinkLifetimeStopReportsNoLimitForOtherEndings(t *testing.T) {
	parent, cancelParent := context.WithCancelCause(t.Context())
	ctx, lifetime := newPresentationUplinkLifetime(parent, time.Minute, time.Minute)
	cancelParent(errPlayerServerStopped)
	require.ErrorIs(t, context.Cause(ctx), errPlayerServerStopped)
	require.NoError(t, lifetime.Stop(ctx))
}

func TestPresentationUplinkAuditReportsOnlyTheCauseThatEndedTheCall(t *testing.T) {
	t.Run("limit reached during the close handshake", func(t *testing.T) {
		ctx, lifetime := newPresentationUplinkLifetime(t.Context(), 100*time.Millisecond, 200*time.Millisecond)
		t.Cleanup(func() { _ = lifetime.Stop(ctx) })
		err := endPresentationUplinkAfterResponse(func(context.Context, connect.Spec, connect.ServerStream) error {
			return nil
		})(ctx, connect.Spec{}, nil)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return ctx.Err() != nil }, time.Second, time.Millisecond)
		require.ErrorIs(t, context.Cause(ctx), errPresentationUplinkMaxLifetime,
			"the idle expiry must stop once the response is sent")
		require.NoError(t, lifetime.Stop(ctx), "a limit reached after the response did not end the call")
	})
	t.Run("limit reached while the response is sent", func(t *testing.T) {
		ctx, lifetime := newPresentationUplinkLifetime(t.Context(), time.Minute, 50*time.Millisecond)
		t.Cleanup(func() { _ = lifetime.Stop(ctx) })
		_ = endPresentationUplinkAfterResponse(func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
			<-ctx.Done()
			return context.Cause(ctx)
		})(ctx, connect.Spec{}, nil)
		require.ErrorIs(t, lifetime.Stop(ctx), errPresentationUplinkMaxLifetime)
	})
}

func TestPresentationUplinkRateLimiterUsesInjectedClock(t *testing.T) {
	now := time.Unix(100, 0)
	limiter := NewPresentationRateLimiter(func() time.Time { return now })
	for range PresentationIntentRateBurst {
		require.True(t, limiter.Allow())
	}
	require.False(t, limiter.Allow())
	now = now.Add(time.Second)
	require.True(t, limiter.Allow())
}
