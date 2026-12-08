package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
)

const (
	// ProtocolVersion is the only MCP revision the endpoint speaks.
	ProtocolVersion = "2026-07-28"
	// EndpointPath is the MCP endpoint. Every other path is 404.
	EndpointPath = "/mcp"

	serverName = "fallout-terminal"

	defaultMaxConnections = 4
	defaultMaxInFlight    = 32
	defaultMaxBodyBytes   = 4 << 20

	// cacheTTL is the ttlMs of the discovery, list, and read results. The
	// catalogue and playbooks are fixed per application version.
	cacheTTL         = time.Hour
	cacheScopePublic = "public"
	resultComplete   = "complete"
)

// JSON-RPC and MCP error codes.
const (
	codeParseError         = -32700
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeInternalError      = -32603
	codeHeaderMismatch     = -32020
	codeMissingCapability  = -32021
	codeUnsupportedVersion = -32022
)

// Reserved _meta keys and extension identifiers.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
	metaSubscriptionID     = "io.modelcontextprotocol/subscriptionId"
	extensionTasks         = "io.modelcontextprotocol/tasks"
	extensionSkills        = "io.modelcontextprotocol/skills"
)

// HTTP headers the transport defines.
const (
	headerProtocolVersion = "MCP-Protocol-Version"
	headerMethod          = "Mcp-Method"
	headerName            = "Mcp-Name"
)

// contentTypeJSON is the media type of request and response bodies.
const contentTypeJSON = "application/json"

// methodToolsCall is the method that calls a tool.
const methodToolsCall = "tools/call"

// recordSource is the source of every adapter record
// (contracts/mcp-endpoint.md § Logging).
const recordSource = "claude"

// Safe categories of the agent.auth.refused record (FR-056).
const (
	recordAuthRefused    = "agent.auth.refused"
	categoryHost         = "host"
	categoryOrigin       = "origin"
	categoryKey          = "key"
	categoryInFlight     = "in_flight"
	categoryStreamLimit  = "stream_limit"
	refusalLogInterval   = time.Minute
	methodListen         = "subscriptions/listen"
	notificationCanceled = "notifications/cancelled"
)

// Config sets the endpoint's address and limits
// (fallout.terminal.config.v1.AgentServerConfig). Zero limits take the
// defaults: 4 streams, 32 requests in flight, and 4 MiB bodies.
type Config struct {
	// Address is the configured loopback listen address, for example
	// "127.0.0.1:3691". A request whose Host differs is refused with 421.
	Address string
	// MaxConnections caps the open subscriptions/listen streams.
	MaxConnections int
	// MaxInFlight caps the requests being served at once.
	MaxInFlight int
	// MaxBodyBytes caps a request body.
	MaxBodyBytes int64
	// ApplicationVersion is reported in serverInfo on every result.
	ApplicationVersion string
}

// Deps are the collaborators of a Handler. Service, Verifier, and Playbooks
// are required.
type Deps struct {
	Service   *agent.Service
	Verifier  *AccessVerifier
	Playbooks *playbooks.Manifest
	// Log receives agent.auth.refused and agent.connection.* records. Nil
	// discards them.
	Log agent.LogSink
	// Clock defaults to agent.SystemClock. It times the keep-alives, the
	// refusal-log throttle, and requestState expiry.
	Clock agent.Clock
}

// Callbacks report endpoint activity to the root composition. Both are
// optional, are called on request goroutines, and must return promptly
// without calling back into the Handler.
type Callbacks struct {
	// OnRequest is called for every admitted request with its self-reported
	// clientInfo, which is for display only.
	OnRequest func(client agent.ClientInfo, at time.Time)
	// OnStreamsChanged is called with the number of open listen streams after
	// each change. Calls are serialized, and the last call carries the
	// current count.
	OnStreamsChanged func(open int)
}

// Handler serves the MCP endpoint: request admission (contracts/
// mcp-endpoint.md § Request admission), JSON-RPC dispatch of the closed
// method set, and listen streams. Mount it on a loopback http.Server whose
// WriteTimeout is zero, because listen streams stay open. Its methods are
// safe for concurrent use.
type Handler struct {
	cfg       Config
	service   *agent.Service
	verifier  *AccessVerifier
	playbooks *playbooks.Manifest
	log       agent.LogSink
	clock     agent.Clock
	callbacks Callbacks
	meta      *resultMeta
	signer    *stateSigner
	tools     map[string]toolDefinition

	inFlight atomic.Int64
	cancels  cancelRegistry
	refusals refusalThrottle
	streams  streamRegistry
}

// NewHandler returns a Handler for cfg. It derives every tool schema once,
// from the whole catalogue, so handlers registered later are listed too.
func NewHandler(cfg Config, deps Deps, callbacks Callbacks) (*Handler, error) {
	switch {
	case cfg.Address == "":
		return nil, errors.New("mcp handler: empty address")
	case deps.Service == nil, deps.Verifier == nil, deps.Playbooks == nil:
		return nil, errors.New("mcp handler: service, verifier, and playbooks are required")
	}
	if cfg.MaxConnections <= 0 {
		cfg.MaxConnections = defaultMaxConnections
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = defaultMaxInFlight
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMaxBodyBytes
	}
	clock := deps.Clock
	if clock == nil {
		clock = agent.SystemClock()
	}
	tools, err := toolDefinitions(agent.Catalogue())
	if err != nil {
		return nil, fmt.Errorf("mcp handler: %w", err)
	}
	signer, err := newStateSigner()
	if err != nil {
		return nil, fmt.Errorf("mcp handler: %w", err)
	}
	signer.now = clock.Now
	return &Handler{
		cfg:       cfg,
		service:   deps.Service,
		verifier:  deps.Verifier,
		playbooks: deps.Playbooks,
		log:       deps.Log,
		clock:     clock,
		callbacks: callbacks,
		meta:      &resultMeta{ServerInfo: implementation{Name: serverName, Version: cfg.ApplicationVersion}},
		signer:    signer,
		tools:     tools,
		cancels:   cancelRegistry{byID: make(map[string]map[*inflight]struct{})},
		refusals:  refusalThrottle{last: make(map[string]time.Time)},
		streams:   streamRegistry{open: make(map[*listenStream]struct{})},
	}, nil
}

// rpcError is a JSON-RPC error together with the HTTP status that carries it.
type rpcError struct {
	status  int
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

func newRPCError(status, code int, message string) *rpcError {
	return &rpcError{status: status, Code: code, Message: message}
}

// invalidParams reports a well-formed request that names something unknown
// or carries unusable parameters. It is a method result, so it travels with
// 200.
func invalidParams(message string) *rpcError {
	return newRPCError(http.StatusOK, codeInvalidParams, message)
}

func headerMismatch(message string) *rpcError {
	return newRPCError(http.StatusBadRequest, codeHeaderMismatch, "Header mismatch: "+message)
}

// headerBodyMismatch refuses a request because the value of the header name
// differs from the body's.
func headerBodyMismatch(name string) *rpcError {
	return headerMismatch(name + " does not match the body")
}

func missingTasksCapability() *rpcError {
	return missingExtension(extensionTasks)
}

// missingExtension refuses a method of an extension the client did not
// declare, naming the extension it needs.
func missingExtension(extension string) *rpcError {
	err := newRPCError(http.StatusBadRequest, codeMissingCapability, "Missing required client capability")
	err.Data = map[string]any{
		"requiredCapabilities": map[string]any{
			"extensions": map[string]any{extension: struct{}{}},
		},
	}
	return err
}

// response is a JSON-RPC response. ID is omitted when the request's ID could
// not be read.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// implementation is MCP's Implementation: a name and a version.
type implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type resultMeta struct {
	ServerInfo implementation `json:"io.modelcontextprotocol/serverInfo"`
}

// resultBase holds the fields every MCP result has. Meta is set only on the
// top-level result of a response.
type resultBase struct {
	ResultType string      `json:"resultType"`
	Meta       *resultMeta `json:"_meta,omitempty"`
}

func (b *resultBase) base() *resultBase {
	return b
}

// result is any MCP result; every result struct embeds resultBase.
type result interface {
	base() *resultBase
}

// emptyResult is the bare acknowledgement of tasks/update and tasks/cancel.
type emptyResult struct {
	resultBase
}

// cacheable holds the caching hints of discovery, list, and read results.
type cacheable struct {
	TTLMs      int64  `json:"ttlMs"`
	CacheScope string `json:"cacheScope"`
}

func publicCache() cacheable {
	return cacheable{TTLMs: cacheTTL.Milliseconds(), CacheScope: cacheScopePublic}
}

// request is one admitted JSON-RPC request. Its context travels beside it,
// as the ctx parameter of the functions that serve it.
type request struct {
	id         json.RawMessage
	method     string
	params     json.RawMessage
	meta       requestMeta
	generation uint64
}

// requestMeta is the per-request protocol metadata of params._meta.
type requestMeta struct {
	clientInfo   agent.ClientInfo
	capabilities agent.Capabilities
	// skills is true when the client declared io.modelcontextprotocol/skills.
	skills bool
}

// clientCapabilities is the part of ClientCapabilities the endpoint reads.
type clientCapabilities struct {
	Elicitation map[string]json.RawMessage `json:"elicitation"`
	Extensions  map[string]json.RawMessage `json:"extensions"`
}

// capabilities maps the declared client capabilities (contracts/
// mcp-endpoint.md § Client capabilities used). An empty elicitation object
// means form mode only.
func (c clientCapabilities) capabilities() agent.Capabilities {
	_, form := c.Elicitation["form"]
	_, url := c.Elicitation["url"]
	return agent.Capabilities{
		Tasks:           present(c.Extensions[extensionTasks]),
		ElicitationForm: c.Elicitation != nil && (form || !url),
	}
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

// method serves one dispatched request; ctx ends when the request does.
type method func(h *Handler, ctx context.Context, req *request) (result, error)

// methods are the dispatched methods besides subscriptions/listen, which
// streams its response.
var methods = map[string]method{
	"server/discover": (*Handler).discover,
	"tools/list":      (*Handler).listTools,
	methodToolsCall:   (*Handler).callTool,
	"resources/list":  (*Handler).listResources,
	"resources/read":  (*Handler).readResource,
	"skills/list":     (*Handler).listSkills,
	"skills/get":      (*Handler).getSkill,
	"tasks/get":       (*Handler).getTask,
	"tasks/update":    (*Handler).updateTask,
	"tasks/cancel":    (*Handler).cancelTask,
}

// nameParams names the params field that Mcp-Name mirrors, per method.
var nameParams = map[string]string{
	methodToolsCall:  "name",
	"resources/read": "uri",
	"tasks/get":      "taskId",
	"tasks/update":   "taskId",
	"tasks/cancel":   "taskId",
}

// ServeHTTP admits a request with the checks of contracts/mcp-endpoint.md
// § Request admission, in order, and dispatches it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != EndpointPath {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	// Checks 1–4 run before the body is read, so a stranger learns nothing
	// beyond the refusal. Checks 1–3 run before the method check too, so a
	// web page's GET or CORS preflight, with or without Origin, is refused
	// and logged like its POST.
	if r.Host != h.cfg.Address {
		h.refuse(w, r, http.StatusMisdirectedRequest, categoryHost, "Misdirected request")
		return
	}
	if _, ok := r.Header["Origin"]; ok {
		h.refuse(w, r, http.StatusForbidden, categoryOrigin, "Forbidden")
		return
	}
	generation, ok := h.verifier.Verify(r.Header.Get("Authorization"))
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.refuse(w, r, http.StatusUnauthorized, categoryKey, "Unauthorized")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.inFlight.Add(1) > int64(h.cfg.MaxInFlight) {
		h.inFlight.Add(-1)
		h.refuseCall(r.Context(), r.Header, message{}, agent.CallBusy)
		h.refuse(w, r, http.StatusServiceUnavailable, categoryInFlight, "Server busy")
		return
	}
	release := sync.OnceFunc(func() { h.inFlight.Add(-1) })
	defer release()

	body, rpcErr := h.readBody(w, r)
	if rpcErr != nil {
		h.refuseBody(w, r, rpcErr)
		return
	}
	msg := parseMessage(body)
	if !acceptsJSONAndSSE(r.Header.Values("Accept")) {
		h.refuseCall(r.Context(), r.Header, msg, agent.CallInvalidRequest)
		writeResponse(w, http.StatusNotAcceptable, response{JSONRPC: "2.0", Error: newRPCError(http.StatusNotAcceptable, codeInvalidRequest, "Not acceptable")})
		return
	}
	if version := r.Header.Get(headerProtocolVersion); version != ProtocolVersion {
		err := newRPCError(http.StatusBadRequest, codeUnsupportedVersion, "Unsupported protocol version")
		err.Data = map[string]any{"supported": []string{ProtocolVersion}, "requested": version}
		h.refuseCall(r.Context(), r.Header, msg, agent.CallInvalidRequest)
		writeResponse(w, err.status, response{JSONRPC: "2.0", ID: msg.id, Error: err})
		return
	}
	if err := msg.checkHeaders(r.Header); err != nil {
		h.refuseCall(r.Context(), r.Header, msg, agent.CallInvalidRequest)
		writeResponse(w, err.status, response{JSONRPC: "2.0", ID: msg.id, Error: err})
		return
	}
	if err := msg.validate(); err != nil {
		h.refuseCall(r.Context(), r.Header, msg, agent.CallInvalidRequest)
		writeResponse(w, err.status, response{JSONRPC: "2.0", ID: msg.id, Error: err})
		return
	}

	if msg.id == nil {
		h.notify(msg)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	req, err := h.admit(msg, generation)
	if err != nil {
		h.refuseCall(r.Context(), r.Header, msg, agent.CallInvalidParams)
		writeResponse(w, err.status, response{JSONRPC: "2.0", ID: msg.id, Error: err})
		return
	}
	if h.callbacks.OnRequest != nil {
		h.callbacks.OnRequest(req.meta.clientInfo, h.clock.Now())
	}

	if req.method == methodListen {
		// A listen stream is never registered for notifications/cancelled:
		// its ID may be another client's too (see cancelRegistry), and a
		// client ends its own stream by closing the connection.
		h.listen(r.Context(), w, req, release)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	unregister := h.cancels.add(msg.idKey, cancel)
	defer unregister()
	h.dispatch(ctx, w, req)
}

// refuseBody answers a body that check 5 refused. It records the refused
// tools/call when the content type or the size was refused, and nothing when
// the body could not be read.
func (h *Handler) refuseBody(w http.ResponseWriter, r *http.Request, rpcErr *rpcError) {
	switch rpcErr.status {
	case http.StatusRequestEntityTooLarge:
		h.refuseCall(r.Context(), r.Header, message{}, agent.CallRequestTooLarge)
	case http.StatusUnsupportedMediaType:
		h.refuseCall(r.Context(), r.Header, message{}, agent.CallInvalidRequest)
	default:
		// The body could not be read, as when the client drops the
		// connection while sending it: the endpoint refused nothing.
	}
	writeResponse(w, rpcErr.status, response{JSONRPC: "2.0", Error: rpcErr})
}

// refuse answers a failed admission check 1–4 with a generic body and logs
// its category, throttled.
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, status int, category, message string) {
	h.logRefusal(r.Context(), category)
	writeResponse(w, status, response{JSONRPC: "2.0", Error: newRPCError(status, codeInvalidRequest, message)})
}

// refuseCall records a tools/call that an authenticated client sent and the
// endpoint refused before dispatch (SC-008). The called tool is the body's
// when the body names it, and Mcp-Name's otherwise, as before the body is
// read. The agent service records only state-changing tools.
func (h *Handler) refuseCall(ctx context.Context, header http.Header, msg message, failure agent.CallFailure) {
	tool, ok := msg.calledTool()
	if !ok {
		tool, ok = headerTool(header)
	}
	if ok {
		h.service.RefuseCall(ctx, tool, failure)
	}
}

// calledTool is the tool a tools/call body names.
func (m message) calledTool() (string, bool) {
	if !m.methodOK || m.method != methodToolsCall {
		return "", false
	}
	return m.stringField(nameParams[methodToolsCall])
}

// headerTool is the tool the routing headers of a tools/call name.
func headerTool(header http.Header) (string, bool) {
	methods, names := header.Values(headerMethod), header.Values(headerName)
	if len(methods) != 1 || methods[0] != methodToolsCall || len(names) != 1 {
		return "", false
	}
	name, err := decodeHeaderValue(names[0])
	return name, err == nil
}

// readBody runs check 5: the content type, then the body size. A body over
// the limit is refused with a message that names the limit (FR-022).
func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, *rpcError) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != contentTypeJSON {
		return nil, newRPCError(http.StatusUnsupportedMediaType, codeInvalidRequest, "Unsupported media type")
	}
	tooLarge := newRPCError(http.StatusRequestEntityTooLarge, codeInvalidRequest,
		fmt.Sprintf("Request body exceeds %s (requestBody)", byteSize(h.cfg.MaxBodyBytes)))
	if r.ContentLength > h.cfg.MaxBodyBytes {
		return nil, tooLarge
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, tooLarge
	}
	if err != nil {
		return nil, newRPCError(http.StatusBadRequest, codeInvalidRequest, "Request body unreadable")
	}
	return body, nil
}

// byteSize writes a size limit as a client reads it: in MiB or KiB when it is
// a whole number of them, and in bytes otherwise.
func byteSize(n int64) string {
	switch {
	case n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// acceptsJSONAndSSE runs check 6: Accept lists both response types.
func acceptsJSONAndSSE(values []string) bool {
	var jsonOK, sseOK bool
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil {
				continue
			}
			switch mediaType {
			case contentTypeJSON:
				jsonOK = true
			case "text/event-stream":
				sseOK = true
			}
		}
	}
	return jsonOK && sseOK
}

// message is a request body as far as it could be read. Checks 7–9 use it
// in order; fields stay empty when the body did not get that far.
type message struct {
	// parseErr is set when the body is not JSON (-32700), and shapeErr when
	// it is JSON but no JSON-RPC message (-32600).
	parseErr, shapeErr bool

	jsonrpc json.RawMessage
	rawID   json.RawMessage
	method  string
	// methodOK is true when the method member is a string.
	methodOK bool
	params   json.RawMessage
	// fields are the members of params when params is an object.
	fields   map[string]json.RawMessage
	response bool

	// id and idKey are set for a request whose ID is valid.
	id    json.RawMessage
	idKey string
}

func parseMessage(body []byte) message {
	if !json.Valid(body) {
		return message{parseErr: true}
	}
	var envelope struct {
		JSONRPC json.RawMessage `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  json.RawMessage `json:"method"`
		Params  json.RawMessage `json:"params"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return message{shapeErr: true}
	}
	msg := message{
		jsonrpc:  envelope.JSONRPC,
		rawID:    envelope.ID,
		params:   envelope.Params,
		response: envelope.Result != nil || envelope.Error != nil,
	}
	msg.methodOK = len(envelope.Method) > 0 && envelope.Method[0] == '"' && json.Unmarshal(envelope.Method, &msg.method) == nil
	if len(envelope.Params) > 0 && envelope.Params[0] == '{' {
		_ = json.Unmarshal(envelope.Params, &msg.fields)
	}
	if key, ok := idKey(envelope.ID); ok {
		msg.id, msg.idKey = envelope.ID, key
	}
	return msg
}

// idKey returns a key that identifies a JSON-RPC request ID: a string or an
// integer, never null (MCP requires IDs).
func idKey(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return "s:" + s, true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

// stringField returns the string member name of params.
func (m message) stringField(name string) (string, bool) {
	raw, ok := m.fields[name]
	if !ok || len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// metaFields returns the members of params._meta.
func (m message) metaFields() map[string]json.RawMessage {
	raw, ok := m.fields["_meta"]
	if !ok {
		return nil
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(raw, &meta) != nil {
		return nil
	}
	return meta
}

// checkHeaders runs check 8: Mcp-Method, Mcp-Name, and MCP-Protocol-Version
// match the body. Notifications need no Mcp-Method, but one that is sent must
// match. A body whose method cannot be read is left to check 9.
func (m message) checkHeaders(header http.Header) *rpcError {
	if m.parseErr || m.shapeErr || !m.methodOK {
		return nil
	}
	isRequest := m.rawID != nil
	if err := m.checkMethodHeader(header, isRequest); err != nil {
		return err
	}
	if field, ok := nameParams[m.method]; ok && isRequest {
		if err := m.checkNameHeader(header, field); err != nil {
			return err
		}
	}
	return m.checkVersionHeader(header)
}

// checkMethodHeader checks Mcp-Method: a request must send it, and one that
// is sent must name the body's method.
func (m message) checkMethodHeader(header http.Header, isRequest bool) *rpcError {
	values, sent := header[headerMethod]
	switch {
	case !sent && isRequest:
		return headerMismatch("missing " + headerMethod)
	case sent && (len(values) != 1 || values[0] != m.method):
		return headerBodyMismatch(headerMethod)
	}
	return nil
}

// checkNameHeader checks the Mcp-Name of a request: it is sent once and
// decodes to the string member field of params.
func (m message) checkNameHeader(header http.Header, field string) *rpcError {
	values, sent := header[headerName]
	if !sent || len(values) != 1 {
		return headerMismatch("missing " + headerName)
	}
	name, err := decodeHeaderValue(values[0])
	if err != nil {
		return headerMismatch(headerName + " is malformed")
	}
	if body, ok := m.stringField(field); !ok || body != name {
		return headerBodyMismatch(headerName)
	}
	return nil
}

// checkVersionHeader checks MCP-Protocol-Version against the protocol
// version of params._meta, when the body carries one.
func (m message) checkVersionHeader(header http.Header) *rpcError {
	var bodyVersion string
	if raw, ok := m.metaFields()[metaProtocolVersion]; ok && json.Unmarshal(raw, &bodyVersion) == nil {
		if bodyVersion != header.Get(headerProtocolVersion) {
			return headerBodyMismatch(headerProtocolVersion)
		}
	}
	return nil
}

const (
	base64Prefix = "=?base64?"
	base64Suffix = "?="
)

// decodeHeaderValue decodes an Mcp-Name value, which may use the Base64
// sentinel form for values that are not plain ASCII.
func decodeHeaderValue(value string) (string, error) {
	for _, c := range []byte(value) {
		if (c < 0x20 || c > 0x7e) && c != '\t' {
			return "", errors.New("header value has invalid characters")
		}
	}
	encoded, ok := strings.CutPrefix(value, base64Prefix)
	if !ok {
		return value, nil
	}
	encoded, ok = strings.CutSuffix(encoded, base64Suffix)
	if !ok {
		return value, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode header value: %w", err)
	}
	return string(decoded), nil
}

// validate runs check 9: the body is one JSON-RPC 2.0 request or
// notification.
func (m message) validate() *rpcError {
	invalid := newRPCError(http.StatusBadRequest, codeInvalidRequest, "Invalid Request")
	switch {
	case m.parseErr:
		return newRPCError(http.StatusBadRequest, codeParseError, "Parse error")
	case m.shapeErr, m.response, !bytes.Equal(m.jsonrpc, []byte(`"2.0"`)), !m.methodOK, m.method == "":
		return invalid
	case m.rawID != nil && m.id == nil:
		return invalid
	case m.params != nil && m.fields == nil:
		return invalid
	}
	return nil
}

// notify handles a notification. Only notifications/cancelled has an effect:
// it cancels the in-flight requests with the named ID, never a listen
// stream.
func (h *Handler) notify(msg message) {
	if msg.method != notificationCanceled {
		return
	}
	if key, ok := idKey(msg.fields["requestId"]); ok {
		h.cancels.cancel(key)
	}
}

// admit checks a request's method and required _meta and reads its client
// capabilities and clientInfo.
func (h *Handler) admit(msg message, generation uint64) (*request, *rpcError) {
	if _, ok := methods[msg.method]; !ok && msg.method != methodListen {
		return nil, newRPCError(http.StatusNotFound, codeMethodNotFound, "Method not found")
	}
	malformed := newRPCError(http.StatusBadRequest, codeInvalidParams, "Invalid params: _meta lacks a required field")
	meta := msg.metaFields()
	var version string
	if json.Unmarshal(meta[metaProtocolVersion], &version) != nil {
		return nil, malformed
	}
	rawCapabilities := meta[metaClientCapabilities]
	var capabilities clientCapabilities
	if len(rawCapabilities) == 0 || rawCapabilities[0] != '{' || json.Unmarshal(rawCapabilities, &capabilities) != nil {
		return nil, malformed
	}
	req := &request{
		id:         msg.id,
		method:     msg.method,
		params:     msg.params,
		generation: generation,
		meta: requestMeta{
			capabilities: capabilities.capabilities(),
			skills:       present(capabilities.Extensions[extensionSkills]),
		},
	}
	// clientInfo is self-reported and for display only, so a malformed one
	// is ignored rather than refused.
	var info implementation
	if json.Unmarshal(meta[metaClientInfo], &info) == nil {
		req.meta.clientInfo = agent.ClientInfo{Name: info.Name, Version: info.Version}
	}
	return req, nil
}

// dispatch runs a method for the request ctx and writes its JSON response.
func (h *Handler) dispatch(ctx context.Context, w http.ResponseWriter, req *request) {
	res, err := methods[req.method](h, ctx, req)
	if err != nil {
		rpcErr, ok := errors.AsType[*rpcError](err)
		if !ok {
			rpcErr = newRPCError(http.StatusInternalServerError, codeInternalError, "Internal error")
		}
		writeResponse(w, rpcErr.status, response{JSONRPC: "2.0", ID: req.id, Error: rpcErr})
		return
	}
	res.base().Meta = h.meta
	writeResponse(w, http.StatusOK, response{JSONRPC: "2.0", ID: req.id, Result: res})
}

// decodeParams decodes a request's params into v. Absent params decode as an
// empty object.
func decodeParams(req *request, v any) error {
	if len(req.params) == 0 {
		return nil
	}
	if err := json.Unmarshal(req.params, v); err != nil {
		return invalidParams("Invalid params")
	}
	return nil
}

func writeResponse(w http.ResponseWriter, status int, resp response) {
	var buf bytes.Buffer
	if err := encodeJSON(&buf, resp); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		_ = encodeJSON(&buf, response{JSONRPC: "2.0", ID: resp.ID, Error: newRPCError(status, codeInternalError, "Internal error")})
	}
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// emit writes one adapter record with "source": "claude", like the agent
// service's records. A panicking sink loses the record and nothing else
// (FR-057).
func (h *Handler) emit(ctx context.Context, event string, fields map[string]any) {
	if h.log == nil {
		return
	}
	defer func() { _ = recover() }()
	fields["source"] = recordSource
	h.log.Log(ctx, event, fields)
}

// refusalThrottle limits agent.auth.refused to one record per category per
// minute (FR-056).
type refusalThrottle struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (h *Handler) logRefusal(ctx context.Context, category string) {
	now := h.clock.Now()
	h.refusals.mu.Lock()
	last, seen := h.refusals.last[category]
	if seen && now.Sub(last) < refusalLogInterval {
		h.refusals.mu.Unlock()
		return
	}
	h.refusals.last[category] = now
	h.refusals.mu.Unlock()
	h.emit(ctx, recordAuthRefused, map[string]any{"category": category})
}

// cancelRegistry finds the in-flight requests that notifications/cancelled
// names. The endpoint is stateless and every client presents the same key,
// while clientInfo is self-reported, so nothing tells a notification's sender
// apart: request IDs are global, and every registered request with the ID is
// cancelled. Listen streams are not registered, so one client can never end
// another's connection (FR-010).
type cancelRegistry struct {
	mu   sync.Mutex
	byID map[string]map[*inflight]struct{}
}

type inflight struct {
	cancel context.CancelFunc
}

// add registers cancel under key and returns the function that unregisters
// it.
func (c *cancelRegistry) add(key string, cancel context.CancelFunc) func() {
	entry := &inflight{cancel: cancel}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID[key] == nil {
		c.byID[key] = make(map[*inflight]struct{})
	}
	c.byID[key][entry] = struct{}{}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.byID[key], entry)
		if len(c.byID[key]) == 0 {
			delete(c.byID, key)
		}
	}
}

func (c *cancelRegistry) cancel(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for entry := range c.byID[key] {
		entry.cancel()
	}
}
