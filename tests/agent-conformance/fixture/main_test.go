package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlaySuiteToolRenamesAReferenceCall(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow_compute",`+
			`"arguments":{"seconds":2,"label":"lifecycle"},"requestState":"s","_meta":{"k":1}}}`))
	r.Header.Set("Mcp-Name", "slow_compute")

	playSuiteTool(r)

	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"wait_for_game_event",`+
		`"arguments":{"timeoutSeconds":2},"requestState":"s","_meta":{"k":1}}}`, string(body))
	assert.Equal(t, int64(len(body)), r.ContentLength)
	assert.Equal(t, "wait_for_game_event", r.Header.Get("Mcp-Name"))
}

func TestPlaySuiteToolKeepsEverythingElse(t *testing.T) {
	tests := []struct {
		name, body, header string
		// wantBody is the body the handler reads; empty means body unchanged.
		wantBody   string
		wantHeader string
	}{
		{
			name:       "a mismatched Mcp-Name still mismatches",
			body:       `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"confirm_delete","arguments":{"filename":"a.txt"}}}`,
			header:     "greet",
			wantBody:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"perform_live_action","arguments":{}}}`,
			wantHeader: "greet",
		},
		{
			name:       "a catalogue tool",
			body:       `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_status","arguments":{}}}`,
			header:     "get_status",
			wantHeader: "get_status",
		},
		{
			name:       "a reference tool the agent cannot play",
			body:       `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"multi_input","arguments":{}}}`,
			header:     "multi_input",
			wantHeader: "multi_input",
		},
		{
			name:       "another method",
			body:       `{"jsonrpc":"2.0","id":4,"method":"tasks/get","params":{"taskId":"slow_compute"}}`,
			header:     "slow_compute",
			wantHeader: "slow_compute",
		},
		{
			name:       "a body that is not a JSON-RPC object",
			body:       `[{"method":"tools/call","params":{"name":"greet"}}]`,
			header:     "greet",
			wantHeader: "greet",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(test.body))
			r.Header.Set("Mcp-Name", test.header)

			playSuiteTool(r)

			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			if test.wantBody == "" {
				assert.Equal(t, test.body, string(body))
			} else {
				assert.JSONEq(t, test.wantBody, string(body))
			}
			assert.Equal(t, test.wantHeader, r.Header.Get("Mcp-Name"))
		})
	}
}

func TestPlaySuiteToolPassesAnOversizedBodyUnread(t *testing.T) {
	body := `{"method":"tools/call","params":{"name":"greet","pad":"` + strings.Repeat("x", maxRewriteBytes) + `"}}`
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))

	playSuiteTool(r)

	got, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, body, string(got), "the handler refuses the whole body")
}
