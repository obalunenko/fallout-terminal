package main

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/mcp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
)

// freeLoopbackAddress returns a loopback address whose port was free a
// moment ago, so the composed listener binds its configured address itself.
func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}

// nonLoopbackAddress returns an IPv4 address of this computer that is not a
// loopback address, or "" when it has none.
func nonLoopbackAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if ok && !network.IP.IsLoopback() && network.IP.To4() != nil {
			return network.IP.String()
		}
	}
	return ""
}

// TestAgentAccessComposedListenerAdmitsOnlyKeyedLoopbackRequests starts the
// production composition (net.Listen, the real MCP handler, and the
// controller) and checks the refusals of contracts/mcp-endpoint.md § Request
// admission over real TCP (SC-007).
func TestAgentAccessComposedListenerAdmitsOnlyKeyedLoopbackRequests(t *testing.T) {
	address := freeLoopbackAddress(t)
	service := agent.NewService(agent.Options{Overseer: agentTestOverseer{}})
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	verifier := &mcp.AccessVerifier{}
	settings := &memoryAgentAccessSettings{}
	controller, err := newAgentAccessController(agentAccessConfig{
		Address:  address,
		Settings: settings,
		Keys:     &fakeAgentKeyStore{},
		Service:  service,
		Verifier: verifier,
		NewEndpoint: func(callbacks mcp.Callbacks) (agentEndpoint, error) {
			return mcp.NewHandler(
				mcp.Config{Address: address, ApplicationVersion: "9.9.9"},
				mcp.Deps{Service: service, Verifier: verifier, Playbooks: manifest},
				callbacks,
			)
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		assert.NoError(t, controller.Shutdown(ctx))
	})
	controller.Restore(t.Context())
	result := controller.Enable(t.Context(), controller.Snapshot().Revision)
	require.True(t, result.OK, "enable: %v", result.ErrorCategory)
	key := commandKey(t, result.ConnectionCommand)
	assert.Contains(t, result.ConnectionCommand, "http://"+address+"/mcp")
	url := "http://" + address + mcp.EndpointPath

	valid := newAgentMCPClient(t, url, address, key)
	status, body := valid.call(t, "server/discover", nil, nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	serverInfo, _ := resultField(body, "_meta").(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)
	assert.Equal(t, "fallout-terminal", serverInfo["name"], "the server identifies itself (FR-011)")

	t.Run("no key", func(t *testing.T) {
		status, _ := newAgentMCPClient(t, url, address, "").call(t, "tools/list", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})
	t.Run("wrong key", func(t *testing.T) {
		wrong, err := mcp.GenerateKey()
		require.NoError(t, err)
		status, _ := newAgentMCPClient(t, url, address, wrong).call(t, "tools/list", nil, nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})
	t.Run("web page origin", func(t *testing.T) {
		req := valid.request(t, t.Context(), "tools/list", nil, nil)
		req.Header.Set("Origin", "http://evil.test")
		status, _ := valid.send(t, req)
		assert.Equal(t, http.StatusForbidden, status)
	})
	t.Run("foreign host", func(t *testing.T) {
		req := valid.request(t, t.Context(), "tools/list", nil, nil)
		req.Host = "localhost.evil:" + portOf(t, address)
		status, _ := valid.send(t, req)
		assert.Equal(t, http.StatusMisdirectedRequest, status)
	})
	t.Run("fifth listen stream", func(t *testing.T) {
		for range 4 {
			valid.listen(t)
		}
		assert.Equal(t, 4, controller.Snapshot().OpenConnections)
		status, body := valid.call(t, "subscriptions/listen", nil, nil)
		assert.Equal(t, http.StatusTooManyRequests, status, "%v", body)
		assert.Equal(t, 4, controller.Snapshot().OpenConnections, "the refusal leaves existing streams open (FR-010)")
	})
	t.Run("loopback only", func(t *testing.T) {
		host, _, err := net.SplitHostPort(address)
		require.NoError(t, err)
		assert.True(t, net.ParseIP(host).IsLoopback())
		lan := nonLoopbackAddress(t)
		if lan == "" {
			t.Skip("this computer has no non-loopback IPv4 address")
		}
		connection, err := net.DialTimeout("tcp", net.JoinHostPort(lan, portOf(t, address)), time.Second)
		if err == nil {
			_ = connection.Close()
		}
		require.Error(t, err, "the endpoint must not be reachable on %s (FR-003)", lan)
	})
}

func portOf(t *testing.T, address string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	_, err = strconv.Atoi(port)
	require.NoError(t, err)
	return port
}
