package player

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1/playerv1connect"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestServerAdmitsHTTP1UnencryptedHTTP2AndWebSocketUplink(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
	require.NoError(t, err)
	server, err := NewServer(t.Context(), Config{
		Address: "127.0.0.1:0",
		Assets: fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>Player</title>")},
		},
		Connect: service,
	})
	require.NoError(t, err)
	_, err = server.Start(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	})

	http1Response, err := http.Get(server.Info().LocalURL)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, http1Response.Body)
	require.NoError(t, err)
	require.NoError(t, http1Response.Body.Close())
	require.Equal(t, 1, http1Response.ProtoMajor)

	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	http2Client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	http2Response, err := http2Client.Get(server.Info().LocalURL)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, http2Response.Body)
	require.NoError(t, err)
	require.NoError(t, http2Response.Body.Close())
	require.Equal(t, 2, http2Response.ProtoMajor)

	const clientID = "server-websocket-tab"
	client := newBrowserLikePlayerClient(http.DefaultClient, server.Info().LocalURL)
	subscription, handle := subscribePlayerTab(t, client, clientID)
	uplink := openPresentationUplink(t, client, clientID, handle)
	require.NotNil(t, receiveSubscriptionMessage(t, subscription).GetPresentationUplinkResult().GetReady())
	_, err = uplink.CloseAndReceive()
	require.NoError(t, err)
}

func TestServerStopClosesOpenWebSocketUplink(t *testing.T) {
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: newConnectTestCoordinator(t)})
	require.NoError(t, err)
	server, err := NewServer(t.Context(), Config{Address: "127.0.0.1:0", Assets: fstest.MapFS{}, Connect: service})
	require.NoError(t, err)
	_, err = server.Start(t.Context())
	require.NoError(t, err)
	stopContext, cancelStop := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	t.Cleanup(cancelStop)
	t.Cleanup(func() { require.NoError(t, server.Stop(stopContext)) })

	const clientID = "server-stop-tab"
	client := newBrowserLikePlayerClient(http.DefaultClient, server.Info().LocalURL)
	subscription, handle := subscribePlayerTab(t, client, clientID)
	uplink := openPresentationUplink(t, client, clientID, handle)
	require.NotNil(t, receiveSubscriptionMessage(t, subscription).GetPresentationUplinkResult().GetReady())

	// http.Server.Shutdown ignores hijacked connections, so Stop must end the uplink itself.
	require.NoError(t, server.Stop(stopContext))
	_, err = uplink.CloseAndReceive()
	require.Error(t, err, "a live uplink would have completed normally")
	require.NoError(t, stopContext.Err(), "stop and uplink closure must finish within 5 seconds")
}

func TestServerStopClosesUnansweringWebSocketUplinkWithinFiveSeconds(t *testing.T) {
	for _, test := range []struct {
		name    string
		budget  time.Duration
		wantErr error
	}{
		{name: "budget longer than the close grace", budget: 10 * time.Second},
		{name: "budget shorter than the close grace", budget: 200 * time.Millisecond, wantErr: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, err := NewConnectService(ConnectServiceConfig{Coordinator: newConnectTestCoordinator(t)})
			require.NoError(t, err)
			server, err := NewServer(t.Context(), Config{Address: "127.0.0.1:0", Assets: fstest.MapFS{}, Connect: service})
			require.NoError(t, err)
			_, err = server.Start(t.Context())
			require.NoError(t, err)
			stopContext, cancelStop := context.WithTimeout(context.WithoutCancel(t.Context()), test.budget)
			t.Cleanup(cancelStop)
			t.Cleanup(func() { _ = server.Stop(stopContext) })

			// The peer completes the handshake and then never answers a close
			// frame, so connect-go's own close handshake cannot finish.
			address := strings.TrimPrefix(server.Info().LocalURL, "http://")
			conn, err := net.Dial("tcp", address)
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nOrigin: http://%s\r\n"+
				"Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"+
				"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: connectrpc.1+proto\r\n\r\n",
				playerv1connect.PlayerServicePresentationUplinkProcedure, address, address)
			require.NoError(t, err)
			reader := bufio.NewReader(conn)
			response, err := http.ReadResponse(reader, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusSwitchingProtocols, response.StatusCode)
			closed := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, reader)
				close(closed)
			}()

			stopStarted := time.Now()
			err = server.Stop(stopContext)
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Eventually(t, func() bool {
				select {
				case <-closed:
					return true
				default:
					return false
				}
			}, time.Second, 10*time.Millisecond, "Stop must close the upgraded connection itself")
			require.Less(t, time.Since(stopStarted), 5*time.Second)
		})
	}
}

func TestServerRecordsOnlyUnexpectedServeExit(t *testing.T) {
	t.Parallel()

	logs := testutil.NewRecordingLogger()
	server := &Server{log: logs}

	server.recordServeExit(http.ErrServerClosed)
	require.Empty(t, logs.Records(), "normal HTTP shutdown must remain silent")

	serveErr := errors.New("listener accept failed")
	server.recordServeExit(serveErr)
	records := logs.Records()
	require.Len(t, records, 1)
	require.Equal(t, "error", records[0].Level)
	require.Equal(t, "player server stopped unexpectedly", records[0].Message)
	require.Equal(t, "player.serve", records[0].Fields["operation"])
	require.Equal(t, "serve_failed", records[0].Fields["error_category"])
	require.NotContains(t, records[0].Fields, "error")
	require.NotContains(t, fmt.Sprintf("%#v", records[0]), serveErr.Error())
}

func TestServerRecordsOnlySafePlayerBoundaryCorrelation(t *testing.T) {
	t.Parallel()

	logs := testutil.NewRecordingLogger()
	server := &Server{log: logs}
	server.recordBoundaryAudit(BoundaryAuditEvent{
		Name: "player.boundary.request_outcome", Outcome: "not-controller",
		SessionID: "logical-1", Role: "observer", RequestID: "request-1", Mode: "navigate",
	})

	records := logs.Records()
	require.Len(t, records, 1)
	require.Equal(t, "warn", records[0].Level)
	require.Equal(t, "player boundary audit event", records[0].Message)
	require.Equal(t, map[string]any{
		"event": "player.boundary.request_outcome", "outcome": "not-controller",
		"session_id": "logical-1", "role": "observer", "request_id": "request-1", "mode": "navigate",
	}, records[0].Fields)
	require.NotContains(t, fmt.Sprintf("%#v", records[0]), "recognition")
}

// TestServerNeverAnswersTheAgentEndpoint checks that /mcp on the player
// server (the LAN address and, through the tunnel, the public link) never
// returns an MCP response (FR-003, SC-007).
func TestServerNeverAnswersTheAgentEndpoint(t *testing.T) {
	coordinator := newConnectTestCoordinator(t)
	service, err := NewConnectService(ConnectServiceConfig{Coordinator: coordinator})
	require.NoError(t, err)
	server, err := NewServer(t.Context(), Config{
		Address: "127.0.0.1:0",
		Assets: fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>Player</title>")},
		},
		Connect: service,
	})
	require.NoError(t, err)
	_, err = server.Start(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	})

	body := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), method, server.Info().LocalURL+"/mcp", strings.NewReader(body))
			require.NoError(t, err)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept", "application/json, text/event-stream")
			request.Header.Set("Authorization", "Bearer ftk_"+strings.Repeat("A", 43))
			request.Header.Set("MCP-Protocol-Version", "2026-07-28")
			request.Header.Set("Mcp-Method", "server/discover")
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			raw, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			require.NotContains(t, string(raw), `"jsonrpc"`)
			require.NotContains(t, string(raw), "io.modelcontextprotocol")
			require.NotContains(t, string(raw), "fallout-terminal")
			require.NotEqual(t, "text/event-stream", response.Header.Get("Content-Type"))
			require.Empty(t, response.Header.Get("MCP-Protocol-Version"))
		})
	}
}
