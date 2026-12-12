package player

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
)

var (
	errPresentationUplinkIdleTimeout = errors.New("presentation uplink idle timeout")
	errPresentationUplinkMaxLifetime = errors.New("presentation uplink maximum lifetime reached")
)

type presentationUplinkLifetimeKey struct{}

// presentationUplinkLifetime bounds one uplink call through its request
// context. A WebSocket uplink has no request body to time, and connect-go
// interrupts a blocked Receive only when the request context ends.
type presentationUplinkLifetime struct {
	ctx          context.Context
	cancel       context.CancelCauseFunc
	stopDeadline context.CancelFunc
	idle         time.Duration
	idleTimer    *time.Timer
	endOnce      sync.Once
	endCause     error
}

// newPresentationUplinkLifetime derives a context that ends idle after the
// last touch, or maximum after now, whichever comes first.
func newPresentationUplinkLifetime(parent context.Context, idle, maximum time.Duration) *presentationUplinkLifetime {
	ctx, cancel := context.WithCancelCause(parent)
	ctx, stopDeadline := context.WithTimeoutCause(ctx, maximum, errPresentationUplinkMaxLifetime)
	lifetime := &presentationUplinkLifetime{cancel: cancel, stopDeadline: stopDeadline, idle: idle}
	lifetime.ctx = context.WithValue(ctx, presentationUplinkLifetimeKey{}, lifetime)
	lifetime.idleTimer = time.AfterFunc(idle, func() { cancel(errPresentationUplinkIdleTimeout) })
	return lifetime
}

// Context returns the bounded context, which carries the touch hook.
func (lifetime *presentationUplinkLifetime) Context() context.Context {
	return lifetime.ctx
}

// Touch postpones the idle expiry. It never extends the maximum lifetime.
// It does nothing on a nil lifetime.
func (lifetime *presentationUplinkLifetime) Touch() {
	if lifetime != nil {
		lifetime.idleTimer.Reset(lifetime.idle)
	}
}

// End fixes the cause that ended the call. A timer that fires later, during
// connect-go's close handshake, is then never taken for that cause. It does
// nothing on a nil lifetime.
func (lifetime *presentationUplinkLifetime) End() {
	if lifetime == nil {
		return
	}
	lifetime.endOnce.Do(func() {
		lifetime.idleTimer.Stop()
		lifetime.endCause = context.Cause(lifetime.ctx)
	})
}

// Stop releases the timers and reports the lifetime limit that ended the
// call, or nil when the call ended for any other reason.
func (lifetime *presentationUplinkLifetime) Stop() error {
	lifetime.End()
	lifetime.stopDeadline()
	lifetime.cancel(nil)
	if errors.Is(lifetime.endCause, errPresentationUplinkIdleTimeout) || errors.Is(lifetime.endCause, errPresentationUplinkMaxLifetime) {
		return lifetime.endCause
	}
	return nil
}

// endPresentationUplinkAfterResponse fixes an uplink's end cause once the
// generated adapter has sent the response, before connect-go's close
// handshake. A limit reached while the response is sent still ends the call.
func endPresentationUplinkAfterResponse(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		defer presentationUplinkLifetimeFrom(ctx).End()
		return next(ctx, spec, stream)
	}
}

// presentationUplinkLifetimeFrom returns the lifetime that bounds the uplink
// owning ctx, or nil when the boundary did not bound it.
func presentationUplinkLifetimeFrom(ctx context.Context) *presentationUplinkLifetime {
	lifetime, _ := ctx.Value(presentationUplinkLifetimeKey{}).(*presentationUplinkLifetime)
	return lifetime
}

// upgradeCloseGrace is how long Stop lets upgraded calls finish connect-go's
// close handshake before it closes their connections. A peer that never
// answers would otherwise hold each one for connect-go's 5 s close timeout.
const upgradeCloseGrace = time.Second

type upgradeConnKey struct{}

// contextWithConn is an http.Server ConnContext. It exposes the connection
// behind each request to upgradedConnections.
func contextWithConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, upgradeConnKey{}, conn)
}

// upgradedConnections tracks the connections that WebSocket handshakes take
// over. http.Server.Shutdown ignores hijacked connections, so Stop closes
// them here.
type upgradedConnections struct {
	mu      sync.Mutex
	closing bool
	open    map[net.Conn]chan struct{}
}

// track serves next and holds each WebSocket handshake's connection until
// next returns. It refuses handshakes that arrive once closing has begun.
func (connections *upgradedConnections) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		conn, ok := request.Context().Value(upgradeConnKey{}).(net.Conn)
		if !ok || !webSocketUpgrade(request) {
			next.ServeHTTP(response, request)
			return
		}
		done := make(chan struct{})
		connections.mu.Lock()
		if connections.closing {
			connections.mu.Unlock()
			http.Error(response, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		if connections.open == nil {
			connections.open = make(map[net.Conn]chan struct{})
		}
		connections.open[conn] = done
		connections.mu.Unlock()
		defer func() {
			connections.mu.Lock()
			delete(connections.open, conn)
			connections.mu.Unlock()
			close(done)
		}()
		next.ServeHTTP(response, request)
	})
}

// close waits up to grace for the tracked calls to end on their own, then
// closes the connections still open and waits for their handlers to return.
// When ctx ends first, it closes them at once and returns ctx's error.
func (connections *upgradedConnections) close(ctx context.Context, grace time.Duration) error {
	connections.mu.Lock()
	connections.closing = true
	open := maps.Clone(connections.open)
	connections.mu.Unlock()
	closeAll := func() {
		for conn := range open {
			_ = conn.Close()
		}
	}
	force := time.AfterFunc(grace, closeAll)
	defer force.Stop()
	for _, done := range open {
		select {
		case <-done:
		case <-ctx.Done():
			closeAll()
			return ctx.Err()
		}
	}
	return nil
}

// uplinkAdmission bounds the uplink calls open at once, in total and per
// peer. A loopback peer, such as the authenticated public ingress or the
// host's own browser, counts only toward the total.
type uplinkAdmission struct {
	mu         sync.Mutex
	slots      int
	perAddress int
	open       int
	byPeer     map[string]int
}

// uplinkPeer returns the key a call from remoteAddr counts under, or "" for
// a loopback peer. net/http always sets host:port; anything else counts as
// a peer of its own.
func uplinkPeer(remoteAddr string) string {
	addrPort, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	if address := addrPort.Addr().Unmap(); !address.IsLoopback() {
		return address.String()
	}
	return ""
}

// acquire takes a slot for a call from peer, or reports false when the total
// or the peer's share is used up.
func (admission *uplinkAdmission) acquire(peer string) bool {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	if admission.open >= admission.slots || peer != "" && admission.byPeer[peer] >= admission.perAddress {
		return false
	}
	admission.open++
	admission.byPeer[peer]++
	return true
}

// release frees the slot that acquire took for peer.
func (admission *uplinkAdmission) release(peer string) {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	admission.open--
	if admission.byPeer[peer]--; admission.byPeer[peer] == 0 {
		delete(admission.byPeer, peer)
	}
}

// handshakeStatus records the first status written through it. connect-go
// writes 101 when it accepts a WebSocket handshake and an error status when
// it refuses one before taking the connection over.
type handshakeStatus struct {
	http.ResponseWriter
	code int
}

func (writer *handshakeStatus) WriteHeader(code int) {
	if writer.code == 0 {
		writer.code = code
	}
	writer.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection to take it over.
func (writer *handshakeStatus) Unwrap() http.ResponseWriter { return writer.ResponseWriter }
