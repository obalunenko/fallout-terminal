// Command fixture serves the agent MCP adapter on an ephemeral loopback port
// for the pinned MCP conformance suite (research R15). It composes the real
// internal/agent/mcp handler and agent.Service over an empty Overseer stub,
// with no open session.
//
// The suite cannot send an Authorization header, so the fixture adds its own
// fixture key to every request before the handler checks it. That
// authenticator lives only in this test binary and is never compiled into the
// application. The fixture prints the endpoint URL on its first output line
// and serves until it is interrupted.
//
// The suite's tasks and input-required-result scenarios call tools of its
// reference server by name, and the agent service serves only its catalogue.
// The fixture therefore registers fixture-only handlers under catalogue tools
// it does not otherwise serve, and renames each reference tool that fits the
// agent service to the catalogue tool that plays it (suiteTools). Those calls
// then run through the agent's real argument decoding, long operations,
// tasks, confirmations, and requestState signing.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/mcp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const fixtureVersion = "0.0.0-conformance"

// maxRewriteBytes bounds the body playSuiteTool reads: the handler's default
// body limit. A larger body passes unread, for the handler to refuse.
const maxRewriteBytes = 4 << 20

// suiteTool is the catalogue tool that plays one reference tool of the suite.
type suiteTool struct {
	tool string
	// arguments maps the reference call's arguments; nil sends {}.
	arguments func(reference json.RawMessage) json.RawMessage
}

// suiteTools are the reference tools the agent service can play. The others
// ask for input the agent never asks for: multi_input (two inputs at once),
// test_tool_with_task (an MRTR round escalated to a task), and the sampling,
// roots, and multiple-input tools of the MRTR scenarios. Their checks stay in
// baseline.yml.
var suiteTools = map[string]suiteTool{
	// The tasks-* scenarios.
	"greet":              {tool: "get_status"},
	"slow_compute":       {tool: "wait_for_game_event", arguments: secondsAsTimeout},
	"failing_job":        {tool: "check_session"},
	"protocol_error_job": {tool: "get_situation"},
	"confirm_delete":     {tool: "perform_live_action"},
	// The input-required-result-* scenarios: one elicitation round.
	"test_input_required_result_elicitation":    {tool: "perform_live_action"},
	"test_input_required_result_request_state":  {tool: "perform_live_action"},
	"test_input_required_result_tampered_state": {tool: "perform_live_action"},
	"test_input_required_result_multi_round":    {tool: "perform_live_action"},
	"test_input_required_result_capabilities":   {tool: "perform_live_action"},
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	address := listener.Addr().String()

	key, err := mcp.GenerateKey()
	if err != nil {
		return err
	}
	verifier := &mcp.AccessVerifier{}
	if _, err := verifier.SetKey(key); err != nil {
		return err
	}
	manifest, err := playbooks.New(fixtureVersion)
	if err != nil {
		return err
	}
	overseer := emptyOverseer{}
	service := agent.NewService(agent.Options{Overseer: overseer})
	var names []string
	for _, skill := range manifest.Skills() {
		names = append(names, skill.Name)
	}
	for _, registration := range []struct {
		tool    string
		handler agent.Handler
	}{
		{"get_status", agent.GetStatus(overseer, agent.StatusInfo{ApplicationVersion: fixtureVersion, Playbooks: names})},
		{"get_session_overview", agent.GetSessionOverview(overseer)},
		// Fixture-only handlers that play the tools of suiteTools.
		{"wait_for_game_event", slowCompute},
		{"check_session", failingJob},
		{"get_situation", protocolErrorJob},
		{"perform_live_action", confirmNothing},
	} {
		if err := service.Register(registration.tool, registration.handler); err != nil {
			return err
		}
	}
	handler, err := mcp.NewHandler(
		mcp.Config{Address: address, ApplicationVersion: fixtureVersion},
		mcp.Deps{Service: service, Verifier: verifier, Playbooks: manifest},
		mcp.Callbacks{},
	)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+key)
			playSuiteTool(r)
			handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	fmt.Printf("http://%s%s\n", address, mcp.EndpointPath) // NOSONAR: loopback test fixture.
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()

	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-stop.Done():
	}
	handler.CloseAll()
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelShutdown()
	return server.Shutdown(shutdown)
}

// playSuiteTool turns a tools/call of a tool in suiteTools into a call of the
// catalogue tool that plays it: it renames the tool in the body and in an
// Mcp-Name header that names it, and maps the arguments. Every other field,
// header, and request passes unchanged, so a header that mismatches the body
// still mismatches it.
func playSuiteTool(r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRewriteBytes+1))
	if err != nil || len(body) > maxRewriteBytes {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
		return
	}
	reference, played, rewritten, ok := rewriteToolCall(body)
	if ok {
		body = rewritten
		if r.Header.Get("Mcp-Name") == reference {
			r.Header.Set("Mcp-Name", played)
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
}

// rewriteToolCall returns body rewritten to call the catalogue tool that
// plays the reference tool it calls, with both names. ok is false when body
// is not a tools/call of a tool in suiteTools.
func rewriteToolCall(body []byte) (reference, played string, rewritten []byte, ok bool) {
	var message map[string]json.RawMessage
	if json.Unmarshal(body, &message) != nil {
		return "", "", nil, false
	}
	var method string
	if json.Unmarshal(message["method"], &method) != nil || method != "tools/call" {
		return "", "", nil, false
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(message["params"], &params) != nil {
		return "", "", nil, false
	}
	if json.Unmarshal(params["name"], &reference) != nil {
		return "", "", nil, false
	}
	tool, ok := suiteTools[reference]
	if !ok {
		return "", "", nil, false
	}
	name, err := json.Marshal(tool.tool)
	if err != nil {
		return "", "", nil, false
	}
	params["name"] = name
	arguments := json.RawMessage(`{}`)
	if tool.arguments != nil {
		arguments = tool.arguments(params["arguments"])
	}
	params["arguments"] = arguments
	if message["params"], err = json.Marshal(params); err != nil {
		return "", "", nil, false
	}
	if rewritten, err = json.Marshal(message); err != nil {
		return "", "", nil, false
	}
	return reference, tool.tool, rewritten, true
}

// secondsAsTimeout maps slow_compute's {"seconds": n} to wait_for_game_event's
// {"timeoutSeconds": n}.
func secondsAsTimeout(reference json.RawMessage) json.RawMessage {
	var arguments struct {
		Seconds uint32 `json:"seconds"`
	}
	_ = json.Unmarshal(reference, &arguments)
	return fmt.Appendf(nil, `{"timeoutSeconds":%d}`, arguments.Seconds)
}

// slowCompute plays slow_compute: a long operation that ends after its
// timeoutSeconds, at once for 0, unless tasks/cancel ends it first.
func slowCompute(_ context.Context, call *agent.Call) (agent.Reply, error) {
	request, _ := call.Request.(*agentv1.WaitForGameEventRequest)
	seconds := request.GetTimeoutSeconds()
	return agent.LongRunning(agent.LongOperation{
		Kind:  agent.OperationEventWait,
		Limit: time.Duration(seconds) * time.Second,
		Run: func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error) {
			if seconds > 0 {
				if err := waitOut(ctx, timedOut); err != nil {
					return nil, err
				}
			}
			return &agentv1.GameEventResult{Message: "Проверочная операция завершилась."}, nil
		},
	}), nil
}

// failingJob plays failing_job: a long operation that ends with a tool error
// after a second.
func failingJob(context.Context, *agent.Call) (agent.Reply, error) {
	return agent.LongRunning(agent.LongOperation{
		Kind:  agent.OperationSessionCheck,
		Limit: time.Second,
		Run: func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error) {
			if err := waitOut(ctx, timedOut); err != nil {
				return nil, err
			}
			return nil, agent.Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, "Проверочная операция завершилась ошибкой.")
		},
	}), nil
}

// protocolErrorJob plays protocol_error_job: a long operation that panics,
// which the agent ends as a failed task with a JSON-RPC error.
func protocolErrorJob(context.Context, *agent.Call) (agent.Reply, error) {
	return agent.LongRunning(agent.LongOperation{
		Kind: agent.OperationSessionCheck,
		Run: func(context.Context, <-chan struct{}) (proto.Message, error) {
			panic("conformance fixture: protocol_error_job")
		},
	}), nil
}

// confirmNothing plays the confirming reference tools: it asks for one
// confirmation and changes nothing when confirmed.
func confirmNothing(context.Context, *agent.Call) (agent.Reply, error) {
	return agent.NeedConfirmation(agent.Confirmation{
		Headline: "Проверочное действие",
		Effects:  []string{"Ничего не меняется"},
		Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
			return &agentv1.LiveActionResult{}, nil
		},
	}), nil
}

// waitOut waits until timedOut closes, or returns ctx's error once ctx ends
// first.
func waitOut(ctx context.Context, timedOut <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timedOut:
		return nil
	}
}

// emptyOverseer is the agent port with no open session. It answers the reads
// the registered tools make; the conformance suite never reaches any other
// port method, which panics through the nil embedded interface.
type emptyOverseer struct {
	agent.Overseer
}

func (emptyOverseer) Snapshot() agent.Snapshot         { return agent.Snapshot{} }
func (emptyOverseer) Status() agent.Status             { return agent.Status{PublicAccess: agent.PublicAccessOff} }
func (emptyOverseer) CheckSession() agent.SessionCheck { return agent.SessionCheck{} }
