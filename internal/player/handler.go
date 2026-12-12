package player

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1/playerv1connect"
)

// ConnectCoordinator is the narrow canonical seam used by the generated
// public service. Recognition never authorizes a mutation by itself.
type ConnectCoordinator interface {
	AttachSubscriptionAndRegister(domain.ConnectionID, *domain.RecognitionHandle, func(*domain.PersonalizedSnapshot)) (*domain.PersonalizedSnapshot, error)
	DetachConnection(domain.ConnectionID)
	SelectCharacterForRecognition(domain.RecognitionHandle, domain.RequestID, domain.BroadcastID, domain.CharacterID) domain.ActionResult
	DispatchPlayerActionForRecognition(domain.RecognitionHandle, domain.RuntimeCommand) domain.ActionResult
	DispatchPlayerAction(domain.ConnectionID, domain.RuntimeCommand) domain.ActionResult
}

// ConnectServiceConfig supplies only transport-independent application
// dependencies. Generated requests and streams remain detached boundary values.
type ConnectServiceConfig struct {
	Coordinator   ConnectCoordinator
	QueueSize     int
	Hub           *SubscriptionHub
	Assets        fs.FS
	OnClientCount func(int)
	BoundaryAudit BoundaryAudit
}

// ConnectService implements the generated public handler with one server
// stream and separately typed unary responsibilities.
type ConnectService struct {
	playerv1connect.UnimplementedPlayerServiceHandler

	coordinator   ConnectCoordinator
	queueSize     int
	hub           *SubscriptionHub
	assets        fs.FS
	onClientCount func(int)
	sequence      atomic.Uint64

	boundaryMu    sync.RWMutex
	boundaryAudit BoundaryAudit
	serverAudit   BoundaryAudit
	serverAuditID uint64
	identities    map[domain.RecognitionHandle]boundaryIdentity
}

type boundaryIdentity struct {
	sessionID domain.LogicalSessionID
	role      domain.PlayerRole
}

// NewConnectService validates the public service's narrow dependencies.
func NewConnectService(config ConnectServiceConfig) (*ConnectService, error) {
	if config.Coordinator == nil {
		return nil, fmt.Errorf("connect player coordinator is not configured")
	}
	if config.QueueSize <= 0 {
		config.QueueSize = defaultSubscriptionQueueSize
	}
	if config.Hub == nil {
		config.Hub = NewSubscriptionHub()
	}
	return &ConnectService{
		coordinator: config.Coordinator, queueSize: config.QueueSize, hub: config.Hub,
		assets: config.Assets, onClientCount: config.OnClientCount,
		boundaryAudit: config.BoundaryAudit, identities: make(map[domain.RecognitionHandle]boundaryIdentity),
	}, nil
}

func (service *ConnectService) registerServerBoundaryAudit(audit BoundaryAudit) func() {
	if service == nil || audit == nil {
		return func() {}
	}
	service.boundaryMu.Lock()
	service.serverAuditID++
	auditID := service.serverAuditID
	service.serverAudit = audit
	service.boundaryMu.Unlock()
	return func() {
		service.boundaryMu.Lock()
		if service.serverAuditID == auditID {
			service.serverAudit = nil
		}
		service.boundaryMu.Unlock()
	}
}

func (service *ConnectService) emitBoundaryAudit(event BoundaryAuditEvent) {
	if service == nil {
		return
	}
	service.boundaryMu.RLock()
	audit := service.boundaryAudit
	serverAudit := service.serverAudit
	service.boundaryMu.RUnlock()
	invokeBoundaryAudit(audit, event)
	invokeBoundaryAudit(serverAudit, event)
}

func invokeBoundaryAudit(audit BoundaryAudit, event BoundaryAuditEvent) {
	if audit == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		audit(event)
	}()
}

func (service *ConnectService) rememberBoundaryIdentity(
	handle domain.RecognitionHandle,
	sessionID domain.LogicalSessionID,
	role domain.PlayerRole,
) {
	if service == nil || handle == "" || sessionID == "" {
		return
	}
	service.boundaryMu.Lock()
	service.identities[handle] = boundaryIdentity{sessionID: sessionID, role: role}
	service.boundaryMu.Unlock()
}

func (service *ConnectService) boundaryIdentity(handle domain.RecognitionHandle) boundaryIdentity {
	if service == nil || handle == "" {
		return boundaryIdentity{}
	}
	service.boundaryMu.RLock()
	identity := service.identities[handle]
	service.boundaryMu.RUnlock()
	return identity
}

func boundaryRequestEvent(
	name string,
	outcome string,
	identity boundaryIdentity,
	requestID domain.RequestID,
	mode string,
) BoundaryAuditEvent {
	return BoundaryAuditEvent{
		Name: name, Outcome: outcome, SessionID: identity.sessionID,
		Role: identity.role, RequestID: requestID, Mode: mode,
	}
}

// NewConnectHandler builds the sole generated public handler with the common
// decoded protobuf limit applied to every procedure, including unknown fields
// and decompressed messages. WebSocket carries the client-streaming uplink;
// it accepts no request headers, because the recognition handle travels in
// the open message, and only same-host origins.
func NewConnectHandler(service *ConnectService) (string, http.Handler) {
	server := connect.NewServer(endPresentationUplinkAfterResponse)
	playerv1connect.RegisterPlayerServiceHandler(server, service)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server, connecthttp.WithReadMaxBytes(MaxUncompressedMessageBytes), connecthttp.WithWebSocket())
	return "/" + playerv1connect.PlayerServiceName + "/", mux
}

// CloseSubscriptions terminates all active physical streams during ordered
// server shutdown. Stream defers still detach canonical connection presence.
func (service *ConnectService) CloseSubscriptions() {
	if service == nil {
		return
	}
	service.hub.CloseAll()
}

// Subscribe attaches before capturing and sending exactly one complete first
// snapshot, then drains only strictly newer queued compound updates.
func (service *ConnectService) Subscribe(ctx context.Context, request *playerv1.SubscribeRequest, stream playerv1connect.PlayerServiceSubscribeServerStream) error {
	if ctx == nil || service == nil || request == nil {
		return connect.NewError(connect.CodeInvalidArgument, "subscribe request is required")
	}
	handle, err := SubscribeRecognition(request)
	if err != nil {
		service.emitBoundaryAudit(BoundaryAuditEvent{
			Name: "player.boundary.recognition", Outcome: "invalid", Mode: "subscribe",
		})
		return publicConnectError(err)
	}
	clientInstanceID, err := SubscribeClientInstance(request)
	if err != nil {
		return publicConnectError(err)
	}
	connectionID := domain.ConnectionID(fmt.Sprintf("connect-%d", service.sequence.Add(1)))
	var physical *Subscription
	var conversionErr error
	snapshot, err := service.coordinator.AttachSubscriptionAndRegister(connectionID, handle, func(attached *domain.PersonalizedSnapshot) {
		generatedSnapshot, adapterErr := SnapshotToProto(attached)
		if adapterErr != nil {
			conversionErr = adapterErr
			return
		}
		first := &playerv1.SubscriptionMessage{Payload: &playerv1.SubscriptionMessage_Snapshot{Snapshot: generatedSnapshot}}
		physical = NewSubscription(ctx, connectionID, attached.PlayerState.SessionID, first, service.queueSize, clientInstanceID)
		service.hub.Register(physical)
	})
	if err != nil {
		service.emitBoundaryAudit(BoundaryAuditEvent{
			Name: "player.boundary.connection", Outcome: "failed", Mode: "subscribe",
		})
		return connect.NewError(connect.CodeUnavailable, "player subscription is temporarily unavailable")
	}
	if conversionErr != nil || snapshot == nil || physical == nil {
		service.coordinator.DetachConnection(connectionID)
		return connect.NewError(connect.CodeInternal, "could not build player snapshot")
	}
	identity := boundaryIdentity{sessionID: snapshot.PlayerState.SessionID, role: snapshot.PlayerState.Role}
	service.rememberBoundaryIdentity(snapshot.RecognitionHandle, identity.sessionID, identity.role)
	recognitionOutcome := "issued"
	if handle != nil {
		recognitionOutcome = "replaced"
		if *handle == snapshot.RecognitionHandle {
			recognitionOutcome = "recognized"
		}
	}
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.recognition", recognitionOutcome, identity, "", "subscribe",
	))
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.connection", "connected", identity, "", "subscribe",
	))
	service.emitClientCount()
	defer func() {
		service.hub.Unregister(connectionID)
		service.emitClientCount()
		service.coordinator.DetachConnection(connectionID)
		service.emitBoundaryAudit(boundaryRequestEvent(
			"player.boundary.connection", "disconnected",
			service.boundaryIdentity(snapshot.RecognitionHandle), "", "subscribe",
		))
	}()

	if err := stream.Send(physical.Snapshot()); err != nil {
		return mapStreamError(err)
	}
	for {
		select {
		case update := <-physical.Updates():
			if err := stream.Send(update); err != nil {
				return mapStreamError(err)
			}
			select {
			case targeted := <-physical.Targeted():
				if err := stream.Send(targeted); err != nil {
					return mapStreamError(err)
				}
			default:
			}
			continue
		default:
		}
		select {
		case <-ctx.Done():
			return connect.NewError(connect.CodeCanceled, "player subscription canceled")
		case <-physical.Done():
			return nil
		case update := <-physical.Updates():
			if err := stream.Send(update); err != nil {
				return mapStreamError(err)
			}
		case targeted := <-physical.Targeted():
			if err := stream.Send(targeted); err != nil {
				return mapStreamError(err)
			}
		}
	}
}

// PresentationUplink receives generated presentation intents while Subscribe
// remains the only downlink. The first frame binds one tab generation to its
// current physical subscription; every intent is revalidated before canonical
// connection-aware dispatch.
func (service *ConnectService) PresentationUplink(ctx context.Context, stream playerv1connect.PlayerServicePresentationUplinkServerStream) (*playerv1.PresentationUplinkResponse, error) {
	if service == nil || ctx == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "presentation uplink is required")
	}
	lifetime := presentationUplinkLifetimeFrom(ctx)
	first, err := stream.Receive()
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "presentation uplink open frame is required")
	}
	lifetime.Touch()
	if first == nil || first.GetOpen() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "presentation uplink must begin with an open frame")
	}
	binding, err := PresentationUplinkOpenFromProto(first.GetOpen())
	if err != nil {
		return nil, publicConnectError(err)
	}
	uplink, err := service.hub.BindUplink(ctx, binding)
	if err != nil {
		code := connect.CodeFailedPrecondition
		if errors.Is(err, errPresentationUplinkLimit) {
			code = connect.CodeResourceExhausted
		}
		return nil, connect.NewError(code, "presentation uplink cannot bind to the current subscription")
	}
	defer service.hub.ReleaseUplink(uplink, errors.New("presentation uplink completed"))

	ready := &playerv1.SubscriptionMessage{Payload: &playerv1.SubscriptionMessage_PresentationUplinkResult{
		PresentationUplinkResult: &playerv1.PresentationUplinkResult{
			ClientInstanceId: binding.ClientInstanceID, UplinkGeneration: binding.Generation,
			Payload: &playerv1.PresentationUplinkResult_Ready{Ready: &playerv1.PresentationUplinkReady{}},
		},
	}}
	if !uplink.Subscription.PublishTargeted(ctx, ready) {
		return nil, connect.NewError(connect.CodeUnavailable, "presentation uplink ready delivery failed")
	}

	processorDone := make(chan error, 1)
	go func() { processorDone <- service.processPresentationUplink(uplink) }()
	for {
		frame, err := stream.Receive()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			uplink.Close(err)
			return nil, mapStreamError(err)
		}
		lifetime.Touch()
		if frame == nil || frame.GetIntent() == nil || frame.GetOpen() != nil {
			uplink.Close(errors.New("presentation uplink frame is invalid"))
			return nil, connect.NewError(connect.CodeInvalidArgument, "presentation uplink intent frame is invalid")
		}
		intent := frame.GetIntent()
		if _, err := PresentationIntentFromProto(intent); err != nil {
			uplink.Close(err)
			return nil, publicConnectError(err)
		}
		if domain.RecognitionHandle(intent.GetRecognitionHandle()) != binding.RecognitionHandle || !service.hub.Current(uplink) {
			uplink.Close(errPresentationUplinkGeneration)
			return nil, connect.NewError(connect.CodeFailedPrecondition, "presentation uplink generation is stale")
		}
		if !uplink.Limiter.Allow() {
			uplink.Close(errPresentationUplinkLimit)
			return nil, connect.NewError(connect.CodeResourceExhausted, "presentation uplink rate limit exceeded")
		}
		if !uplink.Mailbox.Offer(intent) {
			return nil, connect.NewError(connect.CodeCanceled, "presentation uplink closed")
		}
	}

	uplink.Mailbox.Finish()
	if err := <-processorDone; err != nil {
		return nil, err
	}
	return &playerv1.PresentationUplinkResponse{}, nil
}

func (service *ConnectService) processPresentationUplink(uplink *PresentationUplink) error {
	for {
		intent, ok := uplink.Mailbox.Take(uplink.Context)
		if !ok {
			return nil
		}
		if !service.hub.Current(uplink) {
			return connect.NewError(connect.CodeFailedPrecondition, "presentation uplink generation is stale")
		}
		mutation, err := PresentationIntentFromProto(intent)
		if err != nil {
			service.emitInvalidBoundaryRequest("presentation")
			return publicConnectError(err)
		}
		identity := service.boundaryIdentity(uplink.Binding.RecognitionHandle)
		service.emitBoundaryAudit(boundaryRequestEvent(
			"player.boundary.request_received", "received", identity,
			mutation.Command.RequestID, "presentation",
		))
		result := service.coordinator.DispatchPlayerAction(uplink.ConnectionID, mutation.Command)
		service.emitBoundaryAudit(boundaryRequestEvent(
			"player.boundary.request_outcome", control.ActionAuditOutcome(result),
			service.boundaryIdentity(uplink.Binding.RecognitionHandle), mutation.Command.RequestID, "presentation",
		))
		message := &playerv1.SubscriptionMessage{Payload: &playerv1.SubscriptionMessage_PresentationUplinkResult{
			PresentationUplinkResult: &playerv1.PresentationUplinkResult{
				ClientInstanceId: uplink.Binding.ClientInstanceID, UplinkGeneration: uplink.Binding.Generation,
				Payload: &playerv1.PresentationUplinkResult_Action{Action: ActionResultToProto(result)},
			},
		}}
		if !uplink.Subscription.PublishTargeted(uplink.Context, message) {
			return connect.NewError(connect.CodeCanceled, "presentation uplink result delivery canceled")
		}
	}
}

// PublishEffect offers the one preassembled complete generated update carried
// by an ordered coordinator effect. Legacy component envelopes are ignored.
func (service *ConnectService) PublishEffect(effect control.Effect) {
	if service == nil || effect.Update == nil || effect.SessionID == "" {
		return
	}
	update := effect.Update
	if update.Player != nil && update.Player.SessionID == effect.SessionID {
		service.updateBoundaryRole(effect.SessionID, update.Player.Role)
	}
	if update.Player != nil && update.Player.Notice != nil &&
		(update.Player.SessionID != effect.SessionID || update.Player.Role != domain.PlayerRoleActive) {
		update = domain.CloneCompoundUpdate(update)
		update.Player.Notice = nil
	}
	generated, err := CompoundUpdateToProto(update)
	if err != nil {
		return
	}
	service.hub.Offer(effect.SessionID, &playerv1.SubscriptionMessage{Payload: &playerv1.SubscriptionMessage_Update{Update: generated}})
}

func (service *ConnectService) updateBoundaryRole(sessionID domain.LogicalSessionID, role domain.PlayerRole) {
	service.boundaryMu.Lock()
	defer service.boundaryMu.Unlock()
	for handle, identity := range service.identities {
		if identity.sessionID == sessionID {
			identity.role = role
			service.identities[handle] = identity
		}
	}
}

func (service *ConnectService) emitClientCount() {
	if service != nil && service.onClientCount != nil {
		service.onClientCount(service.hub.Count())
	}
}

// SelectCharacter resolves the opaque handle without creating state, executes
// the coordinator transaction once, and offers its authoritative update before
// completing the unary response.
func (service *ConnectService) SelectCharacter(_ context.Context, request *playerv1.SelectCharacterRequest) (*playerv1.ActionResult, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "select character request is required")
	}
	mutation, err := SelectionFromProto(request, "")
	if err != nil {
		service.emitInvalidBoundaryRequest("select-character")
		return nil, publicConnectError(err)
	}
	identity := service.boundaryIdentity(mutation.RecognitionHandle)
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.request_received", "received", identity,
		mutation.Selection.RequestID, "select-character",
	))
	result := service.coordinator.SelectCharacterForRecognition(
		mutation.RecognitionHandle,
		mutation.Selection.RequestID,
		mutation.Selection.BroadcastID,
		mutation.Selection.CharacterID,
	)
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.request_outcome", control.ActionAuditOutcome(result),
		service.boundaryIdentity(mutation.RecognitionHandle), mutation.Selection.RequestID, "select-character",
	))
	return ActionResultToProto(result), nil
}

// Navigate validates the exact action variant and invokes the canonical action once.
func (service *ConnectService) Navigate(_ context.Context, request *playerv1.NavigateRequest) (*playerv1.ActionResult, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "navigate request is required")
	}
	mutation, err := NavigateFromProto(request)
	if err != nil {
		service.emitInvalidBoundaryRequest("navigate")
		return nil, publicConnectError(err)
	}
	return service.dispatchRuntimeMutation(mutation), nil
}

// Guess validates the exact word/filler variant and invokes the canonical action once.
func (service *ConnectService) Guess(_ context.Context, request *playerv1.GuessRequest) (*playerv1.ActionResult, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "guess request is required")
	}
	mutation, err := GuessFromProto(request)
	if err != nil {
		service.emitInvalidBoundaryRequest("guess")
		return nil, publicConnectError(err)
	}
	return service.dispatchRuntimeMutation(mutation), nil
}

// ActivatePattern validates the opaque pattern target and invokes the canonical action once.
func (service *ConnectService) ActivatePattern(_ context.Context, request *playerv1.ActivatePatternRequest) (*playerv1.ActionResult, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "activate pattern request is required")
	}
	mutation, err := ActivatePatternFromProto(request)
	if err != nil {
		service.emitInvalidBoundaryRequest("activate-pattern")
		return nil, publicConnectError(err)
	}
	return service.dispatchRuntimeMutation(mutation), nil
}

// SetPresentation validates one semantic controller-owned view mutation and
// invokes the same ordered coordinator boundary as navigation and hacking.
func (service *ConnectService) SetPresentation(_ context.Context, request *playerv1.SetPresentationRequest) (*playerv1.ActionResult, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "presentation request is required")
	}
	mutation, err := PresentationFromProto(request)
	if err != nil {
		service.emitInvalidBoundaryRequest("presentation")
		return nil, publicConnectError(err)
	}
	return service.dispatchRuntimeMutation(mutation), nil
}

// SoundManifest returns only allowlisted files from the embedded player asset
// filesystem. The typed category is validated before the filesystem is read.
func (service *ConnectService) SoundManifest(ctx context.Context, request *playerv1.SoundManifestRequest) (*playerv1.SoundManifestResponse, error) {
	if service == nil || request == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "sound manifest request is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, connect.NewError(connect.CodeCanceled, "sound manifest request canceled")
	}
	if err := ValidateMessageSize(request); err != nil {
		return nil, publicConnectError(err)
	}
	category, err := SoundCategoryFromProto(request.Category)
	if err != nil {
		return nil, publicConnectError(err)
	}

	assets := make([]string, 0)
	directory := "sounds/" + string(category)
	if service.assets != nil {
		entries, readErr := fs.ReadDir(service.assets, directory)
		if readErr == nil {
			for _, entry := range entries {
				info, infoErr := entry.Info()
				if infoErr != nil || !info.Mode().IsRegular() || path.Base(entry.Name()) != entry.Name() || strings.ContainsAny(entry.Name(), `/\\`) {
					continue
				}
				if _, allowed := allowedSoundExtensions[strings.ToLower(path.Ext(entry.Name()))]; !allowed {
					continue
				}
				assets = append(assets, directory+"/"+entry.Name())
			}
		}
	}
	sort.Strings(assets)
	return SoundManifestToProto(domain.SoundManifest{Category: category, Assets: assets}), nil
}

func (service *ConnectService) dispatchRuntimeMutation(mutation RuntimeMutation) *playerv1.ActionResult {
	identity := service.boundaryIdentity(mutation.RecognitionHandle)
	mode := boundaryRuntimeMode(mutation.Command)
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.request_received", "received", identity, mutation.Command.RequestID, mode,
	))
	result := service.coordinator.DispatchPlayerActionForRecognition(mutation.RecognitionHandle, mutation.Command)
	service.emitBoundaryAudit(boundaryRequestEvent(
		"player.boundary.request_outcome", control.ActionAuditOutcome(result),
		service.boundaryIdentity(mutation.RecognitionHandle), mutation.Command.RequestID, mode,
	))
	return ActionResultToProto(result)
}

func (service *ConnectService) emitInvalidBoundaryRequest(mode string) {
	service.emitBoundaryAudit(BoundaryAuditEvent{
		Name: "player.boundary.request_received", Outcome: "received", Mode: mode,
	})
	service.emitBoundaryAudit(BoundaryAuditEvent{
		Name: "player.boundary.request_outcome", Outcome: "invalid", Mode: mode,
	})
}

func boundaryRuntimeMode(command domain.RuntimeCommand) string {
	switch command.Kind {
	case domain.RuntimeCommandNavigate:
		return "navigate"
	case domain.RuntimeCommandGuess:
		return "guess"
	case domain.RuntimeCommandActivatePattern:
		return "activate-pattern"
	case domain.RuntimeCommandPresentation:
		return "presentation"
	default:
		return "invalid"
	}
}

func publicConnectError(err error) error {
	if errors.Is(err, ErrResourceExhausted) {
		return connect.NewError(connect.CodeResourceExhausted, "public player request exceeds the configured limit")
	}
	return connect.NewError(connect.CodeInvalidArgument, "public player request is invalid")
}

func mapStreamError(err error) error {
	if errors.Is(err, context.Canceled) {
		return connect.NewError(connect.CodeCanceled, "player subscription canceled")
	}
	return connect.NewError(connect.CodeUnavailable, "player subscription ended")
}
