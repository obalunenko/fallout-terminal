package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

const (
	// keepAliveInterval spaces the SSE comment lines that keep an idle listen
	// stream open through client and intermediary timeouts.
	keepAliveInterval = 15 * time.Second

	recordConnectionOpened   = "agent.connection.opened"
	recordConnectionClosed   = "agent.connection.closed"
	notificationAcknowledged = "notifications/subscriptions/acknowledged"
)

// listenStream is one open subscriptions/listen stream, the «connection» of
// FR-010 (data-model.md ListenStream).
type listenStream struct {
	id         string
	openedAt   time.Time
	clientInfo agent.ClientInfo
	generation uint64
	// closing is closed by CloseAll; stop closes it at most once.
	closing chan struct{}
	stop    func()
}

// streamRegistry counts the open listen streams.
type streamRegistry struct {
	mu   sync.Mutex
	open map[*listenStream]struct{}
	// notifyMu serializes OnStreamsChanged calls, so the last call always
	// carries the current count.
	notifyMu sync.Mutex
}

type listenParams struct {
	Notifications struct {
		ToolsListChanged bool            `json:"toolsListChanged"`
		TaskIDs          json.RawMessage `json:"taskIds"`
	} `json:"notifications"`
}

// subscriptionFilter is the part of a requested filter the server honors.
// The tool catalogue is fixed per version, so a list_changed notification
// is never actually sent.
type subscriptionFilter struct {
	ToolsListChanged bool `json:"toolsListChanged,omitempty"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type acknowledgedParams struct {
	Meta          map[string]json.RawMessage `json:"_meta"`
	Notifications subscriptionFilter         `json:"notifications"`
}

// listenEnd is the result that ends a stream gracefully.
type listenEnd struct {
	ResultType string         `json:"resultType"`
	Meta       map[string]any `json:"_meta"`
}

// listen serves subscriptions/listen: an SSE stream that acknowledges the
// subscription and then sends a keep-alive comment every 15 s until the
// client goes away or CloseAll ends it. releaseInFlight frees the request's
// in-flight slot once the stream is admitted, because streams have their
// own limit.
func (h *Handler) listen(ctx context.Context, w http.ResponseWriter, req *request, releaseInFlight func()) {
	var params listenParams
	if len(req.params) > 0 && json.Unmarshal(req.params, &params) != nil {
		h.writeError(w, req, invalidParams("Invalid params"))
		return
	}
	if present(params.Notifications.TaskIDs) && !req.meta.capabilities.Tasks {
		h.writeError(w, req, missingTasksCapability())
		return
	}
	stream, ok := h.openStream(ctx, req)
	if !ok {
		h.logRefusal(ctx, categoryStreamLimit)
		msg := fmt.Sprintf("Too many open listen streams: at most %d are allowed", h.cfg.MaxConnections)
		h.writeError(w, req, newRPCError(http.StatusTooManyRequests, codeInvalidRequest, msg))
		return
	}
	releaseInFlight()
	defer h.closeStream(ctx, req, stream)

	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)

	// Each keep-alive timer is armed before the preceding event is flushed,
	// so one is always pending once the client has read an event.
	tick := make(chan struct{}, 1)
	arm := func() func() bool {
		return h.clock.AfterFunc(keepAliveInterval, func() {
			select {
			case tick <- struct{}{}:
			default:
			}
		})
	}
	stopTimer := arm()
	defer func() { stopTimer() }()

	ack := notification{JSONRPC: "2.0", Method: notificationAcknowledged, Params: acknowledgedParams{
		Meta:          map[string]json.RawMessage{metaSubscriptionID: req.id},
		Notifications: subscriptionFilter{ToolsListChanged: params.Notifications.ToolsListChanged},
	}}
	if writeEvent(w, controller, ack) != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-stream.closing:
			end := response{JSONRPC: "2.0", ID: req.id, Result: listenEnd{
				ResultType: resultComplete,
				Meta:       map[string]any{metaSubscriptionID: req.id, metaServerInfo: h.meta.ServerInfo},
			}}
			_ = writeEvent(w, controller, end)
			return
		case <-tick:
			stopTimer = arm()
			if _, err := w.Write([]byte(": keep-alive\n\n")); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
		}
	}
}

// writeError answers a request with a JSON-RPC error.
func (h *Handler) writeError(w http.ResponseWriter, req *request, err *rpcError) {
	writeResponse(w, err.status, response{JSONRPC: "2.0", ID: req.id, Error: err})
}

// writeEvent writes v as one SSE event of the default message type and
// flushes it.
func writeEvent(w http.ResponseWriter, controller *http.ResponseController, v any) error {
	var buf bytes.Buffer
	buf.WriteString("data: ")
	if err := encodeJSON(&buf, v); err != nil {
		return err
	}
	// encodeJSON ends the data with one newline; a blank line ends the event.
	buf.WriteByte('\n')
	if _, err := w.Write(buf.Bytes()); err != nil {
		return err
	}
	return controller.Flush()
}

// openStream registers a stream for req. It reports false when
// MaxConnections streams are already open.
func (h *Handler) openStream(ctx context.Context, req *request) (*listenStream, bool) {
	closing := make(chan struct{})
	stream := &listenStream{
		id:         newStreamID(),
		openedAt:   h.clock.Now(),
		clientInfo: req.meta.clientInfo,
		generation: req.generation,
		closing:    closing,
		stop:       sync.OnceFunc(func() { close(closing) }),
	}
	h.streams.mu.Lock()
	if len(h.streams.open) >= h.cfg.MaxConnections {
		h.streams.mu.Unlock()
		return nil, false
	}
	h.streams.open[stream] = struct{}{}
	open := len(h.streams.open)
	h.streams.mu.Unlock()

	h.emit(ctx, recordConnectionOpened, map[string]any{"stream_id": stream.id, "open_streams": open})
	h.notifyStreams()
	return stream, true
}

// newStreamID returns a random 64-bit stream ID in hex. It only labels log
// records, so it needs no error path: crypto/rand.Read never fails.
func newStreamID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

func (h *Handler) closeStream(ctx context.Context, req *request, stream *listenStream) {
	h.streams.mu.Lock()
	delete(h.streams.open, stream)
	open := len(h.streams.open)
	h.streams.mu.Unlock()

	// The request context has usually ended by now; the record must not.
	h.emit(context.WithoutCancel(ctx), recordConnectionClosed, map[string]any{"stream_id": stream.id, "open_streams": open})
	h.notifyStreams()
}

// notifyStreams reports the current stream count to OnStreamsChanged.
func (h *Handler) notifyStreams() {
	if h.callbacks.OnStreamsChanged == nil {
		return
	}
	h.streams.notifyMu.Lock()
	defer h.streams.notifyMu.Unlock()
	h.streams.mu.Lock()
	open := len(h.streams.open)
	h.streams.mu.Unlock()
	h.callbacks.OnStreamsChanged(open)
}

// CloseAll ends every open listen stream, for disable, key replacement, and
// shutdown. It returns at once: each stream sends its graceful end and
// closes, and OnStreamsChanged reports the falling count. Streams opened
// afterwards are unaffected.
func (h *Handler) CloseAll() {
	h.streams.mu.Lock()
	defer h.streams.mu.Unlock()
	for stream := range h.streams.open {
		stream.stop()
	}
}
