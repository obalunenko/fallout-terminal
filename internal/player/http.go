package player

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1/playerv1connect"
)

const playerContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; media-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

var (
	allowedSoundExtensions = map[string]struct{}{
		".mp3":  {},
		".wav":  {},
		".ogg":  {},
		".m4a":  {},
		".webm": {},
	}
)

// NewHTTPHandler serves a player filesystem rooted at frontend/client/. The supplied
// filesystem is the handler's complete namespace; no host filesystem paths are
// opened or derived from requests.
func NewHTTPHandler(assets fs.FS) http.Handler {
	return &playerHTTPHandler{assets: assets}
}

// NewApplicationHandler mounts generated Connect procedures before the static
// player application. RPC paths never fall through to the SPA index, and all
// page, generated client, sound, and RPC traffic remains same-origin. Audit
// records uplink refusals and lifetime closures; it may be nil.
func NewApplicationHandler(assets fs.FS, rpcPath string, rpcHandler http.Handler, audit BoundaryAudit) http.Handler {
	return newApplicationHandler(assets, rpcPath, rpcHandler, audit, presentationUplinkLimits{
		idle:       PresentationUplinkIdleLifetime,
		maximum:    PresentationUplinkMaximumLifetime,
		slots:      MaximumConcurrentPresentationUplinks,
		perAddress: MaximumPresentationUplinksPerAddress,
	})
}

// presentationUplinkLimits are the boundary limits for uplink calls. Tests
// shorten them; production uses the exported defaults.
type presentationUplinkLimits struct {
	idle       time.Duration
	maximum    time.Duration
	slots      int
	perAddress int
}

func newApplicationHandler(assets fs.FS, rpcPath string, rpcHandler http.Handler, audit BoundaryAudit, limits presentationUplinkLimits) http.Handler {
	staticHandler := NewHTTPHandler(assets)
	errorWriter := connecthttp.NewErrorWriter()
	// Admission bounds hijacked uplink connections from handshake to call end,
	// before the hub bind limit can see them.
	admission := &uplinkAdmission{slots: limits.slots, perAddress: limits.perAddress, byPeer: map[string]int{}}
	auditUplink := func(outcome string) {
		invokeBoundaryAudit(audit, BoundaryAuditEvent{
			Name: "player.boundary.presentation_uplink", Outcome: outcome, Mode: "presentation_uplink",
		})
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if supportedRPCRequestPath(request.URL.Path, rpcPath) {
			response.Header().Set("X-Content-Type-Options", "nosniff")
			response.Header().Set("Content-Security-Policy", playerContentSecurityPolicy)
			uplink := request.URL.Path == playerv1connect.PlayerServicePresentationUplinkProcedure
			if !validRequestHost(request.Host) {
				if uplink {
					auditUplink("host")
				}
				http.Error(response, http.StatusText(http.StatusForbidden), http.StatusForbidden)
				return
			}
			if !sameHostOrigin(request) {
				if uplink {
					auditUplink("origin")
				}
				http.Error(response, http.StatusText(http.StatusForbidden), http.StatusForbidden)
				return
			}
			upgrade := webSocketUpgrade(request)
			var handshake *handshakeStatus
			switch {
			case uplink:
				if !upgrade {
					auditUplink("not_websocket")
					// A stale tab's request stream keeps its body open, and HTTP/1
					// would drain it before answering. Answer at once instead.
					_ = http.NewResponseController(response).EnableFullDuplex()
					writeConnectBoundaryError(errorWriter, response, request, connect.CodeUnimplemented, "presentation uplink requires WebSocket")
					return
				}
				peer := uplinkPeer(request.RemoteAddr)
				if !admission.acquire(peer) {
					auditUplink("limit")
					http.Error(response, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
					return
				}
				defer admission.release(peer)
				lifetime := newPresentationUplinkLifetime(request.Context(), limits.idle, limits.maximum)
				defer func() {
					switch cause := lifetime.Stop(); {
					case errors.Is(cause, errPresentationUplinkIdleTimeout):
						auditUplink("idle")
					case errors.Is(cause, errPresentationUplinkMaxLifetime):
						auditUplink("lifetime")
					}
				}()
				request = request.WithContext(lifetime.Context())
				handshake = &handshakeStatus{ResponseWriter: response}
				response = handshake
			case upgrade:
				http.Error(response, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
				return
			default:
				if request.ContentLength > MaxEncodedBodyBytes {
					writeConnectBoundaryError(errorWriter, response, request, connect.CodeResourceExhausted, "public player request exceeds the encoded-body limit")
					return
				}
				if err := bufferBoundedRequestBody(request); err != nil {
					writeConnectBoundaryError(errorWriter, response, request, connect.CodeResourceExhausted, "public player request exceeds the encoded-body limit")
					return
				}
			}
			if rpcHandler == nil {
				writeConnectBoundaryError(errorWriter, response, request, connect.CodeUnimplemented, "public player procedure is not implemented")
				return
			}
			rpcHandler.ServeHTTP(response, request)
			if handshake != nil && handshake.code >= http.StatusBadRequest {
				auditUplink("handshake")
			}
			return
		}
		if publicRPCRequestPath(request.URL.Path, rpcPath) {
			response.Header().Set("X-Content-Type-Options", "nosniff")
			response.Header().Set("Content-Security-Policy", playerContentSecurityPolicy)
			writeConnectBoundaryError(errorWriter, response, request, connect.CodeUnimplemented, "public player procedure is not implemented")
			return
		}
		staticHandler.ServeHTTP(response, request)
	})
}

// webSocketUpgrade matches the handshakes connect-go would hijack, so the
// boundary routes exactly the requests that can take over a connection.
func webSocketUpgrade(request *http.Request) bool {
	return request.Method == http.MethodGet &&
		headerHasToken(request.Header, "Connection", "upgrade") &&
		headerHasToken(request.Header, "Upgrade", "websocket")
}

func headerHasToken(header http.Header, key, token string) bool {
	for _, value := range header.Values(key) {
		for field := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(field), token) {
				return true
			}
		}
	}
	return false
}

func supportedRPCRequestPath(requestPath, servicePath string) bool {
	if servicePath == "" {
		return false
	}
	_, supported := map[string]struct{}{
		playerv1connect.PlayerServiceSubscribeProcedure:          {},
		playerv1connect.PlayerServiceSelectCharacterProcedure:    {},
		playerv1connect.PlayerServiceNavigateProcedure:           {},
		playerv1connect.PlayerServiceGuessProcedure:              {},
		playerv1connect.PlayerServiceActivatePatternProcedure:    {},
		playerv1connect.PlayerServiceSetPresentationProcedure:    {},
		playerv1connect.PlayerServicePresentationUplinkProcedure: {},
		playerv1connect.PlayerServiceSoundManifestProcedure:      {},
	}[requestPath]
	return supported
}

func publicRPCRequestPath(requestPath, servicePath string) bool {
	servicePath = strings.TrimSuffix(servicePath, "/")
	if requestPath == servicePath || strings.HasPrefix(requestPath, servicePath+"/") {
		return true
	}
	return strings.HasPrefix(requestPath, "/fallout.terminal.player.v1.")
}

func bufferBoundedRequestBody(request *http.Request) error {
	if request == nil || request.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, MaxEncodedBodyBytes+1))
	closeErr := request.Body.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return fmt.Errorf("close encoded request body: %w", closeErr)
	}
	if len(body) > MaxEncodedBodyBytes {
		return errors.New("encoded request body exceeds limit")
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.ContentLength = int64(len(body))
	return nil
}

func writeConnectBoundaryError(writer *connecthttp.ErrorWriter, response http.ResponseWriter, request *http.Request, code connect.Code, message string) {
	if err := writer.Write(response, request, connect.NewError(code, message)); err != nil {
		http.Error(response, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

func validRequestHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || strings.ContainsAny(host, "/\\\r\n\t @") {
		return false
	}
	if strings.HasPrefix(host, "[") {
		_, _, err := net.SplitHostPort(host)
		return err == nil || strings.HasSuffix(host, "]")
	}
	if strings.Count(host, ":") > 1 {
		return false
	}
	if strings.Contains(host, ":") {
		name, port, err := net.SplitHostPort(host)
		return err == nil && name != "" && port != ""
	}
	return true
}

// sameHostOrigin accepts non-browser clients without Origin and browser
// clients whose HTTP(S) origin host exactly matches the request Host.
func sameHostOrigin(request *http.Request) bool {
	if request == nil {
		return false
	}
	rawOrigin := strings.TrimSpace(request.Header.Get("Origin"))
	if rawOrigin == "" {
		return true
	}
	origin, err := url.Parse(rawOrigin)
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" {
		return false
	}
	return strings.EqualFold(origin.Host, request.Host)
}

type playerHTTPHandler struct {
	assets fs.FS
}

func (handler *playerHTTPHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Content-Security-Policy", playerContentSecurityPolicy)

	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		response.Header().Set("Allow", "GET, HEAD")
		http.Error(response, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if unsafePlayerPath(request.URL) {
		http.NotFound(response, request)
		return
	}
	if strings.HasPrefix(request.URL.Path, "/api/") {
		http.NotFound(response, request)
		return
	}

	handler.serveAsset(response, request)
}

func (handler *playerHTTPHandler) serveAsset(response http.ResponseWriter, request *http.Request) {
	assetPath := strings.TrimPrefix(request.URL.Path, "/")
	if assetPath == "" {
		assetPath = "index.html"
	} else if strings.HasSuffix(assetPath, "/") {
		http.NotFound(response, request)
		return
	}

	if handler.serveExistingFile(response, request, assetPath) {
		return
	}
	if path.Ext(assetPath) == "" && handler.serveExistingFile(response, request, "index.html") {
		return
	}
	http.NotFound(response, request)
}

func (handler *playerHTTPHandler) serveExistingFile(response http.ResponseWriter, request *http.Request, name string) bool {
	if handler.assets == nil {
		return false
	}
	info, err := fs.Stat(handler.assets, name)
	if err != nil || info.IsDir() {
		return false
	}
	contents, err := fs.ReadFile(handler.assets, name)
	if err != nil {
		return false
	}
	http.ServeContent(response, request, name, info.ModTime(), bytes.NewReader(contents))
	return true
}

func unsafePlayerPath(requestURL *url.URL) bool {
	for _, requestPath := range []string{requestURL.Path, requestURL.RawPath} {
		if requestPath == "" {
			continue
		}
		decoded, err := url.PathUnescape(requestPath)
		if err != nil || strings.Contains(decoded, `\`) {
			return true
		}
		for segment := range strings.SplitSeq(decoded, "/") {
			if segment == "." || segment == ".." {
				return true
			}
		}
	}
	return false
}
