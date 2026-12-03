package mcp

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var streamIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestListenAcknowledgesThenKeepsAlive(t *testing.T) {
	h := newHarness(t)
	stream := h.openStream(t, 7, map[string]any{"notifications": map[string]any{
		"toolsListChanged":      true,
		"resourcesListChanged":  true,
		"resourceSubscriptions": []any{"skill://run-live-game/SKILL.md"},
	}}, capsNone)
	if got := stream.resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}

	comment, ack := stream.next(t)
	want := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/subscriptions/acknowledged",
		"params": map[string]any{
			"_meta":         map[string]any{metaSubscriptionID: float64(7)},
			"notifications": map[string]any{"toolsListChanged": true},
		},
	}
	if diff := cmp.Diff(want, ack); comment != "" || diff != "" {
		t.Fatalf("first event: comment %q, acknowledgement (-want +got):\n%s", comment, diff)
	}
	h.waitStreams(t, 1)
	opened := h.sink.events(recordConnectionOpened)
	if len(opened) != 1 || opened[0].fields["open_streams"] != 1 || !streamIDPattern.MatchString(opened[0].fields["stream_id"].(string)) {
		t.Errorf("agent.connection.opened records = %v, want one with a hex stream_id and open_streams 1", opened)
	}

	for range 2 {
		h.clock.Advance(keepAliveInterval)
		if comment, data := stream.next(t); comment == "" || data != nil {
			t.Fatalf("after 15 s: comment %q, data %v; want a keep-alive comment", comment, data)
		}
	}
}

func TestListenOmitsUnsupportedNotifications(t *testing.T) {
	h := newHarness(t)
	stream := h.openStream(t, 1, map[string]any{"notifications": map[string]any{"taskIds": []any{"t_x"}}}, capsTasks)
	_, ack := stream.next(t)
	if diff := cmp.Diff(map[string]any{}, dig(t, ack, "params", "notifications")); diff != "" {
		t.Errorf("acknowledged filter (-want +got):\n%s", diff)
	}
}

func TestListenTaskNotificationsNeedTheExtension(t *testing.T) {
	h := newHarness(t)
	params := map[string]any{"notifications": map[string]any{"taskIds": []any{"t_x"}}}
	h.call(t, methodListen, params, capsNone).rpcError(t, http.StatusBadRequest, codeMissingCapability)
}

func TestListenStreamLimit(t *testing.T) {
	h := newHarness(t)
	var streams []*sseStream
	for id := range int64(4) {
		stream := h.openStream(t, id+1, nil, capsNone)
		stream.next(t)
		streams = append(streams, stream)
	}
	h.waitStreams(t, 4)

	refused := h.do(t, h.rawRequest(t, h.rpcBody(t, 5, methodListen, nil, capsNone)))
	errObj := refused.rpcError(t, http.StatusTooManyRequests, codeInvalidRequest)
	if !strings.Contains(errObj["message"].(string), "at most 4") {
		t.Errorf("refusal message = %q, want the limit", errObj["message"])
	}
	if id := refused.json(t)["id"]; id != float64(5) {
		t.Errorf("refusal id = %v, want 5", id)
	}
	if got := h.sink.events(recordAuthRefused); len(got) != 1 || got[0].fields["category"] != categoryStreamLimit {
		t.Errorf("refusal records = %v, want one stream_limit", got)
	}

	h.clock.Advance(keepAliveInterval)
	for i, stream := range streams {
		if comment, _ := stream.next(t); comment == "" {
			t.Errorf("stream %d stopped after the refusal", i+1)
		}
	}
}

func TestListenReleasesItsInFlightSlot(t *testing.T) {
	h := newHarness(t, func(cfg *Config) { cfg.MaxInFlight = 1 })
	h.openStream(t, 1, nil, capsNone).next(t)
	h.call(t, "server/discover", nil, capsNone).result(t)
}

func TestCloseAllEndsEveryStream(t *testing.T) {
	h := newHarness(t)
	streams := map[int64]*sseStream{}
	for _, id := range []int64{11, 12} {
		streams[id] = h.openStream(t, id, nil, capsNone)
		streams[id].next(t)
	}
	h.waitStreams(t, 2)

	h.handler.CloseAll()
	for id, stream := range streams {
		_, end := stream.next(t)
		want := map[string]any{
			"jsonrpc": "2.0",
			"id":      float64(id),
			"result": map[string]any{
				"resultType": "complete",
				"_meta": map[string]any{
					metaSubscriptionID: float64(id),
					metaServerInfo:     map[string]any{"name": serverName, "version": harnessVersion},
				},
			},
		}
		if diff := cmp.Diff(want, end); diff != "" {
			t.Errorf("stream %d end (-want +got):\n%s", id, diff)
		}
		stream.expectEOF(t)
	}
	h.waitStreams(t, 0)
	if got := len(h.sink.events(recordConnectionClosed)); got != 2 {
		t.Errorf("agent.connection.closed records = %d, want 2", got)
	}

	// The endpoint keeps serving: a stream opened afterwards stays open.
	h.openStream(t, 13, nil, capsNone).next(t)
	h.waitStreams(t, 1)
}

func TestListenClosesWhenTheClientLeaves(t *testing.T) {
	h := newHarness(t)
	stream := h.openStream(t, 1, nil, capsNone)
	stream.next(t)
	h.waitStreams(t, 1)

	_ = stream.resp.Body.Close()
	h.waitStreams(t, 0)
	closed := h.sink.events(recordConnectionClosed)
	if len(closed) != 1 || closed[0].fields["open_streams"] != 0 {
		t.Errorf("agent.connection.closed records = %v, want one with open_streams 0", closed)
	}
}
