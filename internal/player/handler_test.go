package player

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/go-cmp/cmp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1/playerv1connect"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestPresentationUplinkOverWebSocketPublishesReadyAndDispatchesIntents(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator, QueueSize: 2})
	require.NoError(t, err)
	rpcPath, rpcHandler := NewConnectHandler(service)
	server := httptest.NewServer(NewApplicationHandler(nil, rpcPath, rpcHandler, nil))
	t.Cleanup(server.Close)
	client := newBrowserLikePlayerClient(server.Client(), server.URL)

	const clientID = "tab-ready"
	subscription, handle := subscribePlayerTab(t, client, clientID)
	uplink := openPresentationUplink(t, client, clientID, handle)
	ready := receiveSubscriptionMessage(t, subscription).GetPresentationUplinkResult()
	require.Equal(t, clientID, ready.GetClientInstanceId())
	require.Equal(t, uint64(1), ready.GetUplinkGeneration())
	require.NotNil(t, ready.GetReady())

	require.NoError(t, uplink.Send(&playerv1.PresentationUplinkRequest{Payload: &playerv1.PresentationUplinkRequest_Intent{
		Intent: menuPresentationIntent(handle, "presentation-1"),
	}}))
	action := receiveSubscriptionMessage(t, subscription).GetPresentationUplinkResult().GetAction()
	require.Equal(t, "presentation-1", action.GetRequestId(), "the intent must reach the coordinator")
	require.Equal(t, playerv1.ActionReason_ACTION_REASON_UNASSIGNED, action.GetReason())
	_, err = uplink.CloseAndReceive()
	require.NoError(t, err)
}

func TestPresentationUplinkOverWebSocketClosesOnlyTheOversizedUplink(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator, QueueSize: 2})
	require.NoError(t, err)
	rpcPath, rpcHandler := NewConnectHandler(service)
	server := httptest.NewServer(NewApplicationHandler(nil, rpcPath, rpcHandler, nil))
	t.Cleanup(server.Close)
	client := newBrowserLikePlayerClient(server.Client(), server.URL)

	offending, offendingHandle := subscribePlayerTab(t, client, "tab-oversized")
	offendingUplink := openPresentationUplink(t, client, "tab-oversized", offendingHandle)
	require.NotNil(t, receiveSubscriptionMessage(t, offending).GetPresentationUplinkResult().GetReady())
	// A second tab of the same player: its own client instance and uplink.
	survivorID := "tab-survivor"
	survivorContext, cancelSurvivor := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancelSurvivor(errors.New("test subscription closed")) })
	survivor, err := client.Subscribe(survivorContext, &playerv1.SubscribeRequest{ClientInstanceId: &survivorID, RecognitionHandle: &offendingHandle})
	require.NoError(t, err)
	t.Cleanup(func() { _ = survivor.Close() })
	survivorHandle := receiveSubscriptionMessage(t, survivor).GetSnapshot().GetRecognitionHandle()
	survivorUplink := openPresentationUplink(t, client, survivorID, survivorHandle)
	require.NotNil(t, receiveSubscriptionMessage(t, survivor).GetPresentationUplinkResult().GetReady())

	_ = offendingUplink.Send(&playerv1.PresentationUplinkRequest{Payload: &playerv1.PresentationUplinkRequest_Intent{
		Intent: menuPresentationIntent(offendingHandle, strings.Repeat("x", MaxUncompressedMessageBytes)),
	}})
	_, err = offendingUplink.CloseAndReceive()
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "an oversized frame must close its uplink: %v", err)

	require.NoError(t, survivorUplink.Send(&playerv1.PresentationUplinkRequest{Payload: &playerv1.PresentationUplinkRequest_Intent{
		Intent: menuPresentationIntent(survivorHandle, "survivor-1"),
	}}))
	require.Equal(t, "survivor-1", receiveSubscriptionMessage(t, survivor).GetPresentationUplinkResult().GetAction().GetRequestId())
	_, err = survivorUplink.CloseAndReceive()
	require.NoError(t, err)
}

func TestPresentationUplinkOverWebSocketEndsAtIdleAndMaximumLifetime(t *testing.T) {
	for _, test := range []struct {
		name    string
		limits  presentationUplinkLimits
		outcome string
	}{
		{name: "idle", limits: presentationUplinkLimits{idle: 200 * time.Millisecond, maximum: time.Minute, slots: 1}, outcome: "idle"},
		{name: "maximum", limits: presentationUplinkLimits{idle: time.Minute, maximum: 300 * time.Millisecond, slots: 1}, outcome: "lifetime"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, err := NewConnectService(ConnectServiceConfig{Coordinator: newConnectTestCoordinator(t), QueueSize: 2})
			require.NoError(t, err)
			audits := &boundaryAuditRecorder{}
			rpcPath, rpcHandler := NewConnectHandler(service)
			server := httptest.NewServer(newApplicationHandler(nil, rpcPath, rpcHandler, audits.record, test.limits))
			t.Cleanup(server.Close)
			client := newBrowserLikePlayerClient(server.Client(), server.URL)

			subscription, handle := subscribePlayerTab(t, client, "tab-"+test.name)
			uplink := openPresentationUplink(t, client, "tab-"+test.name, handle)
			require.NotNil(t, receiveSubscriptionMessage(t, subscription).GetPresentationUplinkResult().GetReady())
			// Past the limit, a live uplink would complete normally; an ended one reports an error.
			time.Sleep(time.Second)
			_, err = uplink.CloseAndReceive()
			require.Error(t, err, "the server must have ended the uplink")
			want := []BoundaryAuditEvent{{Name: "player.boundary.presentation_uplink", Outcome: test.outcome, Mode: "presentation_uplink"}}
			require.Eventually(t, func() bool { return cmp.Equal(want, audits.events()) }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

func TestPresentationUplinkAuditsAHandshakeConnectGoRefuses(t *testing.T) {
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: newConnectTestCoordinator(t), QueueSize: 2})
	require.NoError(t, err)
	audits := &boundaryAuditRecorder{}
	rpcPath, rpcHandler := NewConnectHandler(service)
	server := httptest.NewServer(newApplicationHandler(nil, rpcPath, rpcHandler, audits.record,
		presentationUplinkLimits{idle: time.Minute, maximum: time.Minute, slots: 1, perAddress: 1}))
	t.Cleanup(server.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+playerv1connect.PlayerServicePresentationUplinkProcedure, nil)
	require.NoError(t, err)
	request.Header.Set("Origin", server.URL)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	// connect-go has no codec for this subprotocol, so it refuses before the hijack.
	request.Header.Set("Sec-WebSocket-Protocol", "unsupported")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	assert.Equal(t, http.StatusBadRequest, response.StatusCode)
	assert.Equal(t, []BoundaryAuditEvent{{Name: "player.boundary.presentation_uplink", Outcome: "handshake", Mode: "presentation_uplink"}}, audits.events())
}

// newBrowserLikePlayerClient calls the player service the way the browser
// does: unary and server-streaming RPCs over HTTP, the uplink over a
// WebSocket, and a same-host Origin on every request.
func newBrowserLikePlayerClient(httpClient *http.Client, baseURL string) playerv1connect.PlayerServiceClient {
	browser := &http.Client{Transport: originTransport{base: httpClient.Transport, origin: baseURL}}
	return playerv1connect.NewPlayerServiceClient(connect.NewClient(connecthttp.NewTransport(
		browser, baseURL, connecthttp.WithReadMaxBytes(0), connecthttp.WithWebSocket(),
	)))
}

type originTransport struct {
	base   http.RoundTripper
	origin string
}

func (transport originTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Origin", transport.origin)
	base := transport.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(request)
}

func subscribePlayerTab(t *testing.T, client playerv1connect.PlayerServiceClient, clientID string) (playerv1connect.PlayerServiceSubscribeClientStream, string) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(errors.New("test subscription closed")) })
	subscription, err := client.Subscribe(ctx, &playerv1.SubscribeRequest{ClientInstanceId: &clientID})
	require.NoError(t, err)
	t.Cleanup(func() { _ = subscription.Close() })
	return subscription, receiveSubscriptionMessage(t, subscription).GetSnapshot().GetRecognitionHandle()
}

func openPresentationUplink(t *testing.T, client playerv1connect.PlayerServiceClient, clientID, handle string) playerv1connect.PlayerServicePresentationUplinkClientStream {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(errors.New("test uplink closed")) })
	uplink, err := client.PresentationUplink(ctx)
	require.NoError(t, err)
	require.NoError(t, uplink.Send(&playerv1.PresentationUplinkRequest{Payload: &playerv1.PresentationUplinkRequest_Open{
		Open: &playerv1.PresentationUplinkOpen{ClientInstanceId: clientID, UplinkGeneration: 1, RecognitionHandle: handle},
	}}))
	return uplink
}

func menuPresentationIntent(handle, requestID string) *playerv1.PresentationIntent {
	return &playerv1.PresentationIntent{
		RecognitionHandle: handle, RequestId: requestID,
		BroadcastId: "broadcast-1", TerminalId: "terminal-1", ContextKey: "menu:root",
		Presentation: &playerv1.ControllerTerminalPresentation{
			ContextKey:   "menu:root",
			Presentation: &playerv1.ControllerTerminalPresentation_Menu{Menu: &playerv1.MenuSelection{TargetId: "docs"}},
		},
	}
}

func TestBoundaryAuditRegistrationReplacesOwnedSinkAndIsolatesPanics(t *testing.T) {
	t.Parallel()

	configuredCalls := 0
	service, err := NewConnectService(ConnectServiceConfig{
		Coordinator: newConnectTestCoordinator(t),
		BoundaryAudit: func(BoundaryAuditEvent) {
			configuredCalls++
			panic("configured audit sink failed")
		},
	})
	require.NoError(t, err)

	firstCalls := 0
	unregisterFirst := service.registerServerBoundaryAudit(func(BoundaryAuditEvent) { firstCalls++ })
	secondCalls := 0
	unregisterSecond := service.registerServerBoundaryAudit(func(BoundaryAuditEvent) { secondCalls++ })

	service.emitBoundaryAudit(BoundaryAuditEvent{Name: "player.boundary.request_received", Outcome: "received"})
	require.Equal(t, 1, configuredCalls)
	require.Zero(t, firstCalls, "a replaced server sink must not remain registered")
	require.Equal(t, 1, secondCalls, "a configured sink panic must not suppress the server sink")

	unregisterFirst()
	service.emitBoundaryAudit(BoundaryAuditEvent{Name: "player.boundary.request_outcome", Outcome: "accepted"})
	require.Equal(t, 2, configuredCalls)
	require.Equal(t, 2, secondCalls, "an obsolete owner must not unregister the current sink")

	unregisterSecond()
	service.emitBoundaryAudit(BoundaryAuditEvent{Name: "player.boundary.request_outcome", Outcome: "accepted"})
	require.Equal(t, 3, configuredCalls)
	require.Equal(t, 2, secondCalls)
}

func TestConnectSubscribeBeginsWithCompleteSnapshotAndSelectsCharacter(t *testing.T) {
	var service *ConnectService
	boundaryAudits := testutil.NewFakeOrderedEffectSink[BoundaryAuditEvent]()
	coordinator := newConnectTestCoordinator(t, func(effect control.Effect) {
		if service != nil {
			service.PublishEffect(effect)
		}
	})
	var err error
	service, err = NewConnectService(ConnectServiceConfig{
		Coordinator: coordinator, BoundaryAudit: boundaryAudits.Enqueue,
	})
	require.NoError(t, err)

	path, handler := NewConnectHandler(service)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := playerv1connect.NewPlayerServiceClient(connect.NewClient(connecthttp.NewTransport(server.Client(), server.URL, connecthttp.WithReadMaxBytes(0))))
	streamContext, cancelStream := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancelStream(errors.New("test subscription closed")) })
	stream, err := client.Subscribe(streamContext, &playerv1.SubscribeRequest{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = stream.Close() })
	first := receiveSubscriptionMessage(t, stream)
	snapshot := first.GetSnapshot()
	require.NotNil(t, snapshot)
	require.NotEmpty(t, snapshot.GetRecognitionHandle())
	require.NotNil(t, snapshot.GetPlayerState())
	require.NotNil(t, snapshot.GetTerminalPresentation().GetNoLiveTerminal())
	require.Nil(t, first.GetUpdate())

	wantPlayer := &playerv1.PlayerState{
		LogicalSessionId: snapshot.GetPlayerState().GetLogicalSessionId(),
		FallbackName:     snapshot.GetPlayerState().GetFallbackName(),
		Role:             playerv1.PlayerRole_PLAYER_ROLE_UNASSIGNED,
		Phase:            playerv1.PlayerPhase_PLAYER_PHASE_SELECTING,
		BroadcastId:      new("broadcast-1"),
		Roster: []*playerv1.RosterEntry{{
			CharacterId:  "character-1",
			DisplayName:  "Lucy",
			Availability: playerv1.RosterAvailability_ROSTER_AVAILABILITY_AVAILABLE,
		}},
	}
	require.Empty(t, cmp.Diff(wantPlayer, snapshot.GetPlayerState(), protocmp.Transform()))

	response, err := client.SelectCharacter(t.Context(), &playerv1.SelectCharacterRequest{
		RecognitionHandle: snapshot.GetRecognitionHandle(),
		RequestId:         "request-1",
		BroadcastId:       "broadcast-1",
		CharacterId:       "character-1",
	})
	require.NoError(t, err)
	require.True(t, response.GetAccepted())
	require.Equal(t, playerv1.ActionReason_ACTION_REASON_ACCEPTED, response.GetReason())
	require.Greater(t, response.GetRevision(), snapshot.GetRevision())
	update := receiveSubscriptionMessage(t, stream).GetUpdate()
	require.NotNil(t, update)
	require.Equal(t, response.GetRevision(), update.GetRevision())
	require.NotNil(t, update.GetPlayerState())

	boundary := boundaryAudits.Values()
	require.Len(t, boundary, 4)
	require.Equal(t, []BoundaryAuditEvent{
		{
			Name: "player.boundary.recognition", Outcome: "issued",
			SessionID: domain.LogicalSessionID(snapshot.GetPlayerState().GetLogicalSessionId()),
			Role:      domain.PlayerRoleUnassigned, Mode: "subscribe",
		},
		{
			Name: "player.boundary.connection", Outcome: "connected",
			SessionID: domain.LogicalSessionID(snapshot.GetPlayerState().GetLogicalSessionId()),
			Role:      domain.PlayerRoleUnassigned, Mode: "subscribe",
		},
		{
			Name: "player.boundary.request_received", Outcome: "received",
			SessionID: domain.LogicalSessionID(snapshot.GetPlayerState().GetLogicalSessionId()),
			Role:      domain.PlayerRoleUnassigned, RequestID: "request-1", Mode: "select-character",
		},
		{
			Name: "player.boundary.request_outcome", Outcome: "accepted",
			SessionID: domain.LogicalSessionID(snapshot.GetPlayerState().GetLogicalSessionId()),
			Role:      domain.PlayerRoleActive, RequestID: "request-1", Mode: "select-character",
		},
	}, boundary)

	cancelStream(errors.New("boundary disconnect"))
	waitContext, cancelWait := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancelWait)
	require.True(t, boundaryAudits.WaitForCount(waitContext, 5))
	disconnected := boundaryAudits.Values()[4]
	require.Equal(t, "player.boundary.connection", disconnected.Name)
	require.Equal(t, "disconnected", disconnected.Outcome)
	require.Equal(t, domain.PlayerRoleActive, disconnected.Role)
}

func TestConnectSubscribeHandleMatrixRejectsInvalidWithoutCanonicalEffects(t *testing.T) {
	tests := []struct {
		name   string
		handle string
	}{
		{name: "blank", handle: ""},
		{name: "whitespace", handle: "not valid"},
		{name: "oversized", handle: strings.Repeat("a", domain.MaxRecognitionHandleBytes+1)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			coordinator := newConnectTestCoordinator(t)
			beforeRevision := coordinator.Revision()
			service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
			require.NoError(t, err)
			path, handler := NewConnectHandler(service)
			mux := http.NewServeMux()
			mux.Handle(path, handler)
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)
			client := playerv1connect.NewPlayerServiceClient(connect.NewClient(connecthttp.NewTransport(server.Client(), server.URL, connecthttp.WithReadMaxBytes(0))))

			stream, err := client.Subscribe(t.Context(), &playerv1.SubscribeRequest{RecognitionHandle: &test.handle})
			if err == nil {
				t.Cleanup(func() { _ = stream.Close() })
				_, err = stream.Receive()
			}
			require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
			require.Equal(t, beforeRevision, coordinator.Revision())
			require.Zero(t, coordinator.ActiveStreamCount())
		})
	}
}

func TestTypedSharedActionHandlersRejectUnassignedSessionWithoutMutation(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	snapshot, err := coordinator.AttachSubscription("connect-test-stream", nil)
	require.NoError(t, err)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
	require.NoError(t, err)
	beforeRevision := coordinator.Revision()

	tests := []struct {
		name string
		call func() (*playerv1.ActionResult, error)
	}{
		{
			name: "navigate",
			call: func() (*playerv1.ActionResult, error) {
				return service.Navigate(t.Context(), &playerv1.NavigateRequest{
					RecognitionHandle: string(snapshot.RecognitionHandle), RequestId: "navigate-1",
					BroadcastId: "broadcast-1", TerminalId: "terminal-1",
					Action: &playerv1.NavigateRequest_Back{Back: &playerv1.NavigateBack{}},
				})
			},
		},
		{
			name: "guess",
			call: func() (*playerv1.ActionResult, error) {
				return service.Guess(t.Context(), &playerv1.GuessRequest{
					RecognitionHandle: string(snapshot.RecognitionHandle), RequestId: "guess-1",
					BroadcastId: "broadcast-1", TerminalId: "terminal-1",
					Target: &playerv1.GuessRequest_WordId{WordId: "word-1"},
				})
			},
		},
		{
			name: "activate pattern",
			call: func() (*playerv1.ActionResult, error) {
				return service.ActivatePattern(t.Context(), &playerv1.ActivatePatternRequest{
					RecognitionHandle: string(snapshot.RecognitionHandle), RequestId: "pattern-1",
					BroadcastId: "broadcast-1", TerminalId: "terminal-1", PatternId: "opaque-pattern-1",
				})
			},
		},
		{
			name: "set presentation",
			call: func() (*playerv1.ActionResult, error) {
				return service.SetPresentation(t.Context(), &playerv1.SetPresentationRequest{
					RecognitionHandle: string(snapshot.RecognitionHandle), RequestId: "presentation-1",
					BroadcastId: "broadcast-1", TerminalId: "terminal-1", ContextKey: "menu:root",
					Presentation: &playerv1.ControllerTerminalPresentation{
						ContextKey:   "menu:root",
						Presentation: &playerv1.ControllerTerminalPresentation_Menu{Menu: &playerv1.MenuSelection{TargetId: "docs"}},
					},
				})
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, err := test.call()
			require.NoError(t, err)
			require.False(t, response.GetAccepted())
			require.Equal(t, playerv1.ActionReason_ACTION_REASON_UNASSIGNED, response.GetReason())
			require.Equal(t, beforeRevision, response.GetRevision())
		})
	}
	require.Equal(t, beforeRevision, coordinator.Revision())
}

func TestTypedHandlersClassifyStructuralDomainAndBoundaryErrorsSafely(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
	require.NoError(t, err)
	beforeRevision := coordinator.Revision()
	secret := "private-recognition-handle"

	structural := []struct {
		name string
		call func() error
	}{
		{
			name: "blank recognition",
			call: func() error {
				_, err := service.Navigate(t.Context(), &playerv1.NavigateRequest{
					RequestId: "request-1", BroadcastId: "broadcast-1", TerminalId: "terminal-1",
					Action: &playerv1.NavigateRequest_Back{Back: &playerv1.NavigateBack{}},
				})
				return err
			},
		},
		{
			name: "oversized request identity",
			call: func() error {
				_, err := service.SelectCharacter(t.Context(), &playerv1.SelectCharacterRequest{
					RecognitionHandle: secret, RequestId: strings.Repeat("r", domain.MaxRequestIDBytes+1),
					BroadcastId: "broadcast-1", CharacterId: "character-1",
				})
				return err
			},
		},
		{
			name: "missing navigation variant",
			call: func() error {
				_, err := service.Navigate(t.Context(), &playerv1.NavigateRequest{
					RecognitionHandle: secret, RequestId: "request-2", BroadcastId: "broadcast-1", TerminalId: "terminal-1",
				})
				return err
			},
		},
		{
			name: "illegal filler coordinates",
			call: func() error {
				_, err := service.Guess(t.Context(), &playerv1.GuessRequest{
					RecognitionHandle: secret, RequestId: "request-3", BroadcastId: "broadcast-1", TerminalId: "terminal-1",
					Target: &playerv1.GuessRequest_Filler{Filler: &playerv1.FillerTarget{Column: 2}},
				})
				return err
			},
		},
	}
	for _, test := range structural {
		t.Run(test.name, func(t *testing.T) {
			err := test.call()
			require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
			require.NotContains(t, err.Error(), secret)
			require.Equal(t, beforeRevision, coordinator.Revision())
		})
	}

	unknown, err := service.ActivatePattern(t.Context(), &playerv1.ActivatePatternRequest{
		RecognitionHandle: "unknown-but-well-formed", RequestId: "request-4", BroadcastId: "broadcast-1",
		TerminalId: "terminal-1", PatternId: "pattern-1",
	})
	require.NoError(t, err)
	require.False(t, unknown.GetAccepted())
	require.Equal(t, playerv1.ActionReason_ACTION_REASON_INVALID_SESSION, unknown.GetReason())
	require.Equal(t, beforeRevision, coordinator.Revision())

	require.Equal(t, playerv1.ActionReason_ACTION_REASON_UNSPECIFIED, ActionResultToProto(domain.ActionResult{Reason: "private-reason"}).GetReason())
	require.Equal(t, connect.CodeCanceled, connect.CodeOf(mapStreamError(context.Canceled)))
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(mapStreamError(errors.New("private dependency detail"))))
	require.NotContains(t, mapStreamError(errors.New("private dependency detail")).Error(), "private dependency detail")
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(publicConnectError(ErrResourceExhausted)))
}

func TestConnectPublishesPersistenceFailureNoticeOnlyToControllerAndClearsIt(t *testing.T) {
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: newConnectTestCoordinator(t)})
	require.NoError(t, err)

	controller := NewSubscription(t.Context(), "controller-stream", "controller-session", subscriptionSnapshot(1), 4)
	observer := NewSubscription(t.Context(), "observer-stream", "observer-session", subscriptionSnapshot(1), 4)
	service.hub.Register(controller)
	service.hub.Register(observer)
	t.Cleanup(service.CloseSubscriptions)

	controllerState := &domain.PlayerState{
		SessionID: "controller-session", FallbackName: "Игрок 1",
		Role: domain.PlayerRoleActive, Phase: domain.PlayerPhaseControlling,
	}
	setDomainPlayerNotice(t, controllerState, "command-persistence-failed")
	service.PublishEffect(control.Effect{
		SessionID: "controller-session",
		Update:    &domain.CompoundUpdate{Revision: 2, Player: controllerState},
	})

	controllerUpdate := (<-controller.Updates()).GetUpdate()
	require.NotNil(t, controllerUpdate)
	require.Equal(t,
		playerv1.PlayerNoticeKind_PLAYER_NOTICE_KIND_COMMAND_PERSISTENCE_FAILED,
		controllerUpdate.GetPlayerState().GetNotice().GetKind(),
	)
	select {
	case unexpected := <-observer.Updates():
		assert.Failf(t, "controller notice leaked", "observer received %#v", unexpected)
	default:
	}

	observerState := &domain.PlayerState{
		SessionID: "observer-session", FallbackName: "Игрок 2",
		Role: domain.PlayerRoleObserver, Phase: domain.PlayerPhaseObserving,
	}
	service.PublishEffect(control.Effect{
		SessionID: "observer-session",
		Update:    &domain.CompoundUpdate{Revision: 2, Player: observerState},
	})
	observerUpdate := (<-observer.Updates()).GetUpdate()
	require.NotNil(t, observerUpdate)
	require.Nil(t, observerUpdate.GetPlayerState().GetNotice())

	clearDomainOptionalField(t, controllerState, "Notice")
	service.PublishEffect(control.Effect{
		SessionID: "controller-session",
		Update:    &domain.CompoundUpdate{Revision: 3, Player: controllerState},
	})
	cleared := (<-controller.Updates()).GetUpdate()
	require.NotNil(t, cleared)
	require.Nil(t, cleared.GetPlayerState().GetNotice())
}

func TestNavigateHandlerKeepsOrdinaryCommandOnExistingTypedPath(t *testing.T) {
	base := newConnectTestCoordinator(t)
	coordinator := &recordingActionCoordinator{ConnectCoordinator: base}
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
	require.NoError(t, err)

	request := &playerv1.NavigateRequest{
		RecognitionHandle: "recognition-ordinary", RequestId: "ordinary-request",
		BroadcastId: "broadcast-ordinary", TerminalId: "terminal-ordinary",
		Action: &playerv1.NavigateRequest_Command{Command: &playerv1.NavigateCommand{NodeId: "diagnostic"}},
	}
	response, err := service.Navigate(t.Context(), request)
	require.NoError(t, err)
	require.True(t, response.GetAccepted())
	require.Equal(t, playerv1.ActionReason_ACTION_REASON_ACCEPTED, response.GetReason())
	require.Equal(t, domain.RecognitionHandle("recognition-ordinary"), coordinator.handle)
	require.Equal(t, domain.RuntimeCommandNavigate, coordinator.command.Kind)
	require.Equal(t, "command", coordinator.command.Action)
	require.Equal(t, "diagnostic", coordinator.command.NodeID)
	require.NotEmpty(t, coordinator.command.PayloadFingerprint)

	firstFingerprint := coordinator.command.PayloadFingerprint
	replayed, err := service.Navigate(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, response, replayed)
	require.Equal(t, 2, coordinator.calls)
	require.Equal(t, firstFingerprint, coordinator.command.PayloadFingerprint,
		"the generated ordinary request must retain exact replay identity")
}

func TestPublicDescriptorAndProceduresExcludeEveryPrivateDesktopCapability(t *testing.T) {
	var symbols []string
	var collectMessages func(protoreflect.MessageDescriptors)
	collectMessages = func(messages protoreflect.MessageDescriptors) {
		for index := 0; index < messages.Len(); index++ {
			message := messages.Get(index)
			symbols = append(symbols, string(message.FullName()))
			for fieldIndex := 0; fieldIndex < message.Fields().Len(); fieldIndex++ {
				symbols = append(symbols, string(message.Fields().Get(fieldIndex).FullName()))
			}
			collectMessages(message.Messages())
		}
	}
	for _, file := range []protoreflect.FileDescriptor{
		playerv1.File_fallout_terminal_player_v1_player_proto,
		playerv1.File_fallout_terminal_player_v1_terminal_proto,
		playerv1.File_fallout_terminal_player_v1_navigation_proto,
	} {
		collectMessages(file.Messages())
		for enumIndex := 0; enumIndex < file.Enums().Len(); enumIndex++ {
			enum := file.Enums().Get(enumIndex)
			symbols = append(symbols, string(enum.FullName()))
			for valueIndex := 0; valueIndex < enum.Values().Len(); valueIndex++ {
				symbols = append(symbols, string(enum.Values().Get(valueIndex).FullName()))
			}
		}
		for serviceIndex := 0; serviceIndex < file.Services().Len(); serviceIndex++ {
			service := file.Services().Get(serviceIndex)
			symbols = append(symbols, string(service.FullName()))
			for methodIndex := 0; methodIndex < service.Methods().Len(); methodIndex++ {
				symbols = append(symbols, string(service.Methods().Get(methodIndex).FullName()))
			}
		}
	}
	publicSurface := strings.ToLower(strings.Join(symbols, "\n") + playerv1connect.PlayerServiceName +
		playerv1connect.PlayerServiceSubscribeProcedure + playerv1connect.PlayerServiceSelectCharacterProcedure +
		playerv1connect.PlayerServiceNavigateProcedure + playerv1connect.PlayerServiceGuessProcedure +
		playerv1connect.PlayerServiceActivatePatternProcedure + playerv1connect.PlayerServiceSetPresentationProcedure +
		playerv1connect.PlayerServiceSoundManifestProcedure)
	for _, forbidden := range []string{
		"desktop", "dialog", "openurl", "forcehacksuccess", "resetfailedhack", "runtimestatus",
		"serverinformation", "credential", "secretword", "logicalsessionstate", "coordinationstate",
		"pendingcommandexecution", "resolvecommandexecution", "commandexecutiondecision", "confirmationtext",
		"commandstates", "resetcommandstate", "resetterminalcommandstates", "sessionstateevent",
		"sessionstateresult", "filepath", "approve",
	} {
		require.NotContains(t, publicSurface, forbidden)
	}
}

type recordingActionCoordinator struct {
	ConnectCoordinator
	handle  domain.RecognitionHandle
	command domain.RuntimeCommand
	calls   int
}

func (coordinator *recordingActionCoordinator) DispatchPlayerActionForRecognition(handle domain.RecognitionHandle, command domain.RuntimeCommand) domain.ActionResult {
	coordinator.calls++
	coordinator.handle = handle
	coordinator.command = command
	return domain.ActionResult{
		RequestID: command.RequestID, Accepted: true,
		Reason: domain.ActionReasonAccepted, Revision: 42,
	}
}

func newConnectTestCoordinator(t *testing.T, publish ...func(control.Effect)) *control.Service {
	t.Helper()
	ids := testutil.NewFakeOpaqueIDSource("broadcast-1", "session-1", "recognition-1")
	var enqueue func(control.Effect)
	if len(publish) > 0 {
		enqueue = publish[0]
	}
	coordinator := control.New(control.Config{IDs: ids, Enqueue: enqueue})
	_, err := coordinator.InstallPlayerConfig(domain.PlayerConfigHandle{Path: "/private/player.json", Version: 1, Name: "Vault 33"}, []domain.CharacterRosterEntry{{ID: "character-1", Name: "Lucy", Intelligence: 1}})
	require.NoError(t, err)
	_, err = coordinator.StartBroadcast()
	require.NoError(t, err)
	return coordinator
}

func receiveSubscriptionMessage(t *testing.T, stream playerv1connect.PlayerServiceSubscribeClientStream) *playerv1.SubscriptionMessage {
	t.Helper()
	message, err := stream.Receive()
	require.NoError(t, err)
	return message
}
