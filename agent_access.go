package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/mcp"
	agentaccessv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agentaccess/v1"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

const (
	// agentStopBudget is the agent's share of the 5 s shutdown budget. It also
	// bounds the listener stop of «Выключить» and «Новый ключ» (FR-007).
	agentStopBudget = 2 * time.Second
	// agentLastRequestInterval throttles events that only move the last
	// request (data-model.md AgentAccess state.Revision).
	agentLastRequestInterval = time.Second
	// agentClientDisplayRunes caps the self-reported client shown in the panel.
	agentClientDisplayRunes = 64
	// agentServerName is the name a connection command registers in Claude
	// Code; its playbooks appear as /fallout-terminal:<playbook> (FR-011).
	agentServerName = "fallout-terminal"
)

// The agent.access.* records and their source (contracts/mcp-endpoint.md
// § Logging).
const (
	recordAgentAccessEnabled      = "agent.access.enabled"
	recordAgentAccessDisabled     = "agent.access.disabled"
	recordAgentAccessKeyReplaced  = "agent.access.key_replaced"
	recordAgentAccessListenFailed = "agent.access.listen_failed"
	recordAgentAccessSource       = "claude"
)

const (
	agentAccessOff       = agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF
	agentAccessWaiting   = agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING
	agentAccessConnected = agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_CONNECTED
	agentAccessFailed    = agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_FAILED

	agentAccessNoError          = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_UNSPECIFIED
	agentAccessAddressInUse     = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE
	agentAccessStoreLocked      = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED
	agentAccessStoreDenied      = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED
	agentAccessStoreUnavailable = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_UNAVAILABLE
	agentAccessConflict         = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_CONFLICT
	agentAccessInternal         = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_INTERNAL
	agentAccessKeyMissing       = agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_KEY_MISSING
)

// agentAccessCategoryPrefix is the enum value prefix that category names drop.
const agentAccessCategoryPrefix = "AGENT_ACCESS_ERROR_CATEGORY_"

// agentKeyStore is the secure-store port of the agent access key.
// *platform.AgentKeyStore implements it.
type agentKeyStore interface {
	Presence(ctx context.Context) (bool, error)
	Replace(ctx context.Context, key []byte) error
	Delete(ctx context.Context) error
	WithKey(ctx context.Context, use func(key []byte) error) error
}

// agentAccessSettingsStore persists agentAccessPreferences.
// *agentAccessSettingsFile implements it.
type agentAccessSettingsStore interface {
	Load() (agentAccessPreferences, error)
	Save(agentAccessPreferences) error
}

// agentEndpoint is the MCP handler the listener serves. *mcp.Handler
// implements it.
type agentEndpoint interface {
	http.Handler
	CloseAll()
}

// agentAccessStatus is the redacted, secret-free status behind the
// «ПОМОЩНИК CLAUDE» panel (fallout.terminal.agentaccess.v1.AgentAccessSnapshot).
type agentAccessStatus struct {
	State         agentaccessv1.AgentAccessState
	ErrorCategory agentaccessv1.AgentAccessErrorCategory
	// Endpoint is the URL Claude Code connects to, for example
	// http://127.0.0.1:3691/mcp.
	Endpoint        string
	KeyPresent      bool
	OpenConnections int
	// LastRequest is the time of the last admitted request; zero before one.
	LastRequest time.Time
	// LastClient is the self-reported client of the last request, for display
	// only.
	LastClient string
	// Revision advances on every state, connection-count, confirmation-count,
	// and preference change.
	Revision             uint64
	WaitingConfirmations int
}

// agentAccessResult is the result of Enable, Disable, and ReplaceKey.
type agentAccessResult struct {
	OK            bool
	ErrorCategory agentaccessv1.AgentAccessErrorCategory
	Status        agentAccessStatus
	// ConnectionCommand is the one secret-bearing value: set only on first
	// enable and after key replacement, and never stored, evented, or logged
	// (research R4, SC-006).
	ConnectionCommand string
}

// agentAccessConfig configures an agentAccessController.
type agentAccessConfig struct {
	// Address is the fixed loopback listen address
	// (ApplicationConfig.agent_server.address).
	Address  string
	Settings agentAccessSettingsStore
	Keys     agentKeyStore
	// Service is the agent core whose confirmations and long operations end
	// on disable, key replacement, and shutdown.
	Service *agent.Service
	// Verifier is the endpoint's key check, filled through Keys.WithKey.
	Verifier *mcp.AccessVerifier
	// NewEndpoint builds the MCP handler with the controller's callbacks.
	NewEndpoint func(mcp.Callbacks) (agentEndpoint, error)
	// Listen binds the address. Nil means net.Listen("tcp", address).
	Listen func(address string) (net.Listener, error)
	// GenerateKey defaults to mcp.GenerateKey.
	GenerateKey func() (string, error)
	// Clock defaults to agent.SystemClock. It throttles last-request events.
	Clock agent.Clock
	// Log receives the agent.access.* records. Nil discards them.
	Log agent.LogSink
	// Publish receives every new status, outside the controller's locks. It
	// must not call back into the controller.
	Publish func(agentAccessStatus)
	// StopStateDelivery ends the agent's state delivery at shutdown.
	StopStateDelivery func()
}

// agentAccessController owns the local agent endpoint behind the
// «ПОМОЩНИК CLAUDE» panel (data-model.md AgentAccess state):
//
//   - Restore, at startup, reconciles the key-present hint and enables access
//     again when the GM left it on, without ever failing startup.
//   - Enable, Disable, and ReplaceKey are the GM's commands. Each carries the
//     snapshot revision it was based on; a revision from before the last
//     accepted command is refused with CONFLICT.
//   - Shutdown stops the listener within agentStopBudget, even while a
//     command waits on the secure store's prompt.
//
// Disable, key replacement, and shutdown stop admitting requests and
// applying confirmed changes, close the listen streams, and only then
// withdraw waiting confirmations and cancel and clear long operations
// (FR-007).
// Its methods are safe for concurrent use.
type agentAccessController struct {
	address  string
	endpoint string
	settings agentAccessSettingsStore
	keys     agentKeyStore
	service  *agent.Service
	verifier *mcp.AccessVerifier
	handler  agentEndpoint
	listen   func(address string) (net.Listener, error)
	generate func() (string, error)
	clock    agent.Clock
	log      agent.LogSink
	publishf func(agentAccessStatus)
	stopFeed func()

	// commandMu serializes Restore and the commands, which start and stop
	// the listener. Shutdown never takes it: a command holds it while it
	// waits on the secure store, whose prompt can outlast the shutdown
	// budget.
	commandMu sync.Mutex
	// commanded is set under commandMu once a GM command is accepted. The
	// GM's choice is then newer than the stored preference, so a Restore
	// that runs later leaves access alone.
	commanded bool

	// mu guards the fields below. The callbacks take only mu, so a listener
	// stop never waits on them.
	mu sync.Mutex
	// listener is the running listener. A command registers it under mu
	// only while closed is unset, and Shutdown takes it under mu, so no
	// listener outlives Shutdown.
	listener *agentListener
	// closed is set by Shutdown.
	closed    bool
	status    agentAccessStatus
	prefs     agentAccessPreferences
	listening bool
	// lastRequestPublished and requestPublishDue throttle last-request
	// events.
	lastRequestPublished time.Time
	requestPublishDue    bool

	publishMu sync.Mutex
}

// agentListener is one running HTTP server of the endpoint.
type agentListener struct {
	server *http.Server
	// cancel ends the context of every request it serves, so a waiting
	// handler returns promptly on stop.
	cancel context.CancelFunc
	served chan struct{}
}

// newAgentAccessController validates cfg and builds the endpoint. The
// address must be a loopback IP literal with a fixed port (research R3).
func newAgentAccessController(cfg agentAccessConfig) (*agentAccessController, error) {
	if err := validateAgentAddress(cfg.Address); err != nil {
		return nil, err
	}
	switch {
	case cfg.Settings == nil, cfg.Keys == nil, cfg.Service == nil, cfg.Verifier == nil, cfg.NewEndpoint == nil:
		return nil, errors.New("agent access: settings, keys, service, verifier, and endpoint are required")
	}
	c := &agentAccessController{
		address:  cfg.Address,
		endpoint: "http://" + cfg.Address + mcp.EndpointPath, // NOSONAR: loopback only (validateAgentAddress).
		settings: cfg.Settings,
		keys:     cfg.Keys,
		service:  cfg.Service,
		verifier: cfg.Verifier,
		listen:   cfg.Listen,
		generate: cfg.GenerateKey,
		clock:    cfg.Clock,
		log:      cfg.Log,
		publishf: cfg.Publish,
		stopFeed: cfg.StopStateDelivery,
		prefs:    defaultAgentAccessPreferences(),
	}
	if c.listen == nil {
		c.listen = func(address string) (net.Listener, error) { return net.Listen("tcp", address) }
	}
	if c.generate == nil {
		c.generate = mcp.GenerateKey
	}
	if c.clock == nil {
		c.clock = agent.SystemClock()
	}
	c.status = agentAccessStatus{State: agentAccessOff, Endpoint: c.endpoint}
	handler, err := cfg.NewEndpoint(mcp.Callbacks{OnRequest: c.onRequest, OnStreamsChanged: c.onStreamsChanged})
	if err != nil {
		return nil, fmt.Errorf("agent access: build endpoint: %w", err)
	}
	c.handler = handler
	return c, nil
}

// validateAgentAddress accepts only an IPv4 loopback literal with a port in
// 1–65535, as constitution 8.5.0 (Local Agent Access, Reachability)
// requires; 0.0.0.0, [::], [::1], LAN addresses, host names, and port 0 are
// refused.
func validateAgentAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("agent access address %q: %w", address, err)
	}
	if ip := net.ParseIP(host); ip == nil || ip.To4() == nil || !ip.IsLoopback() {
		return fmt.Errorf("agent access address %q is not an IPv4 loopback address", address)
	}
	if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
		return fmt.Errorf("agent access address %q has no fixed port", address)
	}
	return nil
}

// Snapshot returns the current status.
func (c *agentAccessController) Snapshot() agentAccessStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Restore loads the preference, reconciles the key-present hint with the
// secure store, and enables access again when the GM left it on
// (data-model.md AgentAccess state.Startup). A failure leaves access FAILED
// with its category; it never fails startup (FR-009, FR-060). A preference
// left on whose key is missing from the secure store is saved off and
// leaves access FAILED with KEY_MISSING, so the panel says why.
//
// Restore does nothing once a GM command ran or access runs, and a restore
// cut short by quitting ends quietly (see cutShort).
func (c *agentAccessController) Restore(ctx context.Context) {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if c.isClosed() || c.commanded || c.running() {
		return
	}
	prefs, err := c.settings.Load()
	if err != nil {
		// A recovered or unreadable file leaves the defaults: access off.
		prefs = defaultAgentAccessPreferences()
	}
	c.mu.Lock()
	c.prefs = prefs
	c.status.Revision = max(c.status.Revision, prefs.Revision)
	c.status.KeyPresent = prefs.KeyPresentHint
	c.mu.Unlock()

	present, err := c.keys.Presence(ctx)
	if err != nil {
		if c.cutShort(ctx) {
			return
		}
		if prefs.EnabledPreference {
			c.fail(agentAccessSecretCategory(err))
			return
		}
		// Access stays off, but the panel learns the stored revision and key
		// hint; otherwise the GM's first command would be refused as stale.
		c.publish()
		return
	}
	next := prefs
	next.KeyPresentHint = present
	keyMissing := prefs.EnabledPreference && !present
	if keyMissing {
		// The key is gone, so the configured client cannot connect anyway.
		// Access stays off, and the next «Включить» creates a key and shows
		// its command.
		next.EnabledPreference = false
		c.record(recordAgentAccessDisabled, agentAccessCategoryName(agentAccessKeyMissing))
	}
	if next != prefs {
		c.savePreferences(next)
	}
	c.mu.Lock()
	c.status.KeyPresent = present
	if keyMissing {
		// The panel says why the GM's «on» was not honored rather than a
		// plain «Выключен» (FR-001).
		c.status.State = agentAccessFailed
		c.status.ErrorCategory = agentAccessKeyMissing
		c.status.Revision++
	}
	c.mu.Unlock()
	if next.EnabledPreference {
		if category := c.start(ctx); category != agentAccessNoError {
			if !c.cutShort(ctx) {
				c.fail(category)
			}
			return
		}
		c.record(recordAgentAccessEnabled, "restore")
	}
	c.publish()
}

// cutShort reports whether quitting has begun for a restore whose context is
// ctx: App.Shutdown ends that context and then closes access. A restore whose
// secure-store call or start fails then fails because of quitting, not of
// the store, so it publishes no status and writes no failure record.
func (c *agentAccessController) cutShort(ctx context.Context) bool {
	return ctx.Err() != nil || c.isClosed()
}

// Enable saves the GM's choice and starts the endpoint. On first enable it
// creates and stores the key and returns the connection command once; when
// that first enable fails, it deletes the key and saves the choice off
// again. A key the secure store refuses to delete stays stored, so the
// failure then shows its command instead (see failWithShownKey). A secure
// store that cannot say whether a key is stored also saves the choice off,
// unless a key is known to exist.
func (c *agentAccessController) Enable(ctx context.Context, expectedRevision uint64) agentAccessResult {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if failure, refused := c.refuse(expectedRevision); refused {
		return failure
	}
	c.commanded = true
	if c.running() {
		return agentAccessResult{OK: true, Status: c.Snapshot()}
	}
	prefs := c.preferences()
	prefs.EnabledPreference = true
	if !c.savePreferences(prefs) {
		return c.fail(agentAccessInternal)
	}

	present, err := c.keys.Presence(ctx)
	if err != nil {
		category := agentAccessSecretCategory(err)
		if !c.Snapshot().KeyPresent {
			// No key is known to exist, for example on a first «Включить»
			// with the store locked: a restart that can read the store may
			// find none and would report KEY_MISSING instead of category.
			return c.failWithoutKey(category)
		}
		return c.fail(category)
	}
	var key string
	if !present {
		if key, err = c.storeNewKey(ctx); err != nil {
			return c.failWithoutKey(agentAccessSecretCategory(err))
		}
	}
	if category := c.start(ctx); category != agentAccessNoError {
		if key == "" {
			return c.fail(category)
		}
		// Never leave a key whose command was not shown: delete it, and the
		// next «Включить» creates another one. The deletion outlives a
		// command whose context ended.
		if err := c.keys.Delete(context.WithoutCancel(ctx)); err != nil {
			return c.failWithShownKey(category, key)
		}
		c.setKeyPresent(false)
		return c.failWithoutKey(category)
	}
	c.keepKeyHint(true)
	result := agentAccessResult{OK: true}
	category := "stored_key"
	if key != "" {
		result.ConnectionCommand = agentConnectionCommand(c.endpoint, key, false)
		category = "new_key"
	}
	c.record(recordAgentAccessEnabled, category)
	c.publish()
	result.Status = c.Snapshot()
	return result
}

// Disable saves the preference off and stops the endpoint. The key stays
// stored.
func (c *agentAccessController) Disable(ctx context.Context, expectedRevision uint64) agentAccessResult {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if failure, refused := c.refuse(expectedRevision); refused {
		return failure
	}
	c.commanded = true
	c.stop(ctx, agentAccessOff, agentAccessNoError)
	prefs := c.preferences()
	prefs.EnabledPreference = false
	saved := c.savePreferences(prefs)
	c.record(recordAgentAccessDisabled, "gm")
	c.publish()
	if !saved {
		// Access is off either way; only the choice was not persisted.
		return agentAccessResult{ErrorCategory: agentAccessInternal, Status: c.Snapshot()}
	}
	return agentAccessResult{OK: true, Status: c.Snapshot()}
}

// ReplaceKey stores a new key and, while access is on, restarts the endpoint
// with it: the old key is refused from then on, and its streams, waiting
// confirmations, and long operations end (FR-006). It returns the new
// connection command, preceded by the remove line.
func (c *agentAccessController) ReplaceKey(ctx context.Context, expectedRevision uint64) agentAccessResult {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if failure, refused := c.refuse(expectedRevision); refused {
		return failure
	}
	c.commanded = true
	key, err := c.storeNewKey(ctx)
	if err != nil {
		// The old key stays stored and, while access is on, keeps working.
		category := agentAccessSecretCategory(err)
		c.record(recordAgentAccessKeyReplaced, agentAccessCategoryName(category))
		return agentAccessResult{ErrorCategory: category, Status: c.Snapshot()}
	}
	c.keepKeyHint(true)
	result := agentAccessResult{OK: true, ConnectionCommand: agentConnectionCommand(c.endpoint, key, true)}
	if c.running() {
		c.stop(ctx, agentAccessOff, agentAccessNoError)
		if category := c.start(ctx); category != agentAccessNoError {
			// The new key is stored either way, so its command is still
			// shown once.
			failed := c.fail(category)
			failed.ConnectionCommand = result.ConnectionCommand
			return failed
		}
	}
	c.record(recordAgentAccessKeyReplaced, "gm")
	c.publish()
	result.Status = c.Snapshot()
	return result
}

// Shutdown stops the endpoint within agentStopBudget, ends confirmations and
// long operations, and stops the agent's state delivery. The preference is
// kept, so the next start restores access. Later commands are refused. It
// does not wait for a command in progress, which may wait on the secure
// store's prompt: the command then finds the controller closed and starts
// no listener.
func (c *agentAccessController) Shutdown(ctx context.Context) error {
	open, running := c.markClosed()
	if !open {
		return nil
	}
	c.stop(ctx, agentAccessOff, agentAccessNoError)
	if running {
		c.record(recordAgentAccessDisabled, "shutdown")
	}
	if c.stopFeed != nil {
		c.stopFeed()
	}
	return nil
}

// markClosed marks the controller closed and reports whether it was open and
// whether a listener ran. It takes publishMu, which every publication holds
// while it reads closed and delivers, so a publication in progress is
// delivered first and none follows.
func (c *agentAccessController) markClosed() (open, running bool) {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false, false
	}
	c.closed = true
	return true, c.listener != nil
}

// setWaitingConfirmations reports the number of Overseer-card confirmations
// waiting for the GM; the root CardSink calls it (data-model.md AgentAccess
// state.Revision).
func (c *agentAccessController) setWaitingConfirmations(count int) {
	c.mu.Lock()
	changed := c.status.WaitingConfirmations != count
	if changed {
		c.status.WaitingConfirmations = count
		c.status.Revision++
	}
	c.mu.Unlock()
	if changed {
		c.publish()
	}
}

// agentCardSink is the agent's agent.CardSink (FR-035). Every change of the
// Overseer-card confirmations publishes agent-confirmations, for the
// Overseer's cards and the system notifications of feature 028, and sets the
// waiting-confirmation count of the «ПОМОЩНИК CLAUDE» panel. Root
// composition binds it once the App and the access controller exist;
// publications before then are dropped, because no confirmation can wait
// before access is enabled.
type agentCardSink struct {
	mu       sync.Mutex
	revision uint64
	publish  func(AgentConfirmationsEvent)
	count    func(int)
}

// bind sets where the cards go: publish receives every event and count
// every waiting count. Neither may call back into the agent service.
func (sink *agentCardSink) bind(publish func(AgentConfirmationsEvent), count func(int)) {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	sink.publish = publish
	sink.count = count
}

// PublishCards implements agent.CardSink. The agent service calls it one at a
// time, so events leave in revision order.
func (sink *agentCardSink) PublishCards(cards []agent.Card) {
	sink.mu.Lock()
	publish, count := sink.publish, sink.count
	if publish == nil || count == nil {
		sink.mu.Unlock()
		return
	}
	sink.revision++
	event := routeAgentConfirmationsEvent(cards, sink.revision)
	sink.mu.Unlock()
	count(len(event.Cards))
	publish(event)
}

// refuse checks a command before it runs. A revision from before the last
// accepted command, or one the GM cannot have seen, is CONFLICT; nothing is
// accepted after Shutdown.
// The caller holds commandMu.
func (c *agentAccessController) refuse(expectedRevision uint64) (agentAccessResult, bool) {
	c.mu.Lock()
	stale := expectedRevision < c.prefs.Revision || expectedRevision > c.status.Revision
	status, closed := c.status, c.closed
	c.mu.Unlock()
	switch {
	case closed:
		return agentAccessResult{ErrorCategory: agentAccessInternal, Status: status}, true
	case stale:
		return agentAccessResult{ErrorCategory: agentAccessConflict, Status: status}, true
	}
	return agentAccessResult{}, false
}

func (c *agentAccessController) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// running reports whether a listener runs.
func (c *agentAccessController) running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listener != nil
}

func (c *agentAccessController) preferences() agentAccessPreferences {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.prefs
}

// savePreferences persists prefs as a new accepted change: its revision is
// the next snapshot revision, so commands based on an older snapshot become
// stale.
func (c *agentAccessController) savePreferences(prefs agentAccessPreferences) bool {
	c.mu.Lock()
	c.status.Revision++
	prefs.Revision = c.status.Revision
	c.mu.Unlock()
	if err := c.settings.Save(prefs); err != nil {
		return false
	}
	c.mu.Lock()
	c.prefs = prefs
	c.mu.Unlock()
	return true
}

// keepKeyHint records that a key is stored. The hint is not authoritative,
// so a failed save is ignored.
func (c *agentAccessController) keepKeyHint(present bool) {
	c.mu.Lock()
	c.status.KeyPresent = present
	prefs := c.prefs
	c.mu.Unlock()
	if prefs.KeyPresentHint != present {
		prefs.KeyPresentHint = present
		c.savePreferences(prefs)
	}
}

// storeNewKey generates a key and stores it. The returned key is for the
// connection command only.
func (c *agentAccessController) storeNewKey(ctx context.Context) (string, error) {
	key, err := c.generate()
	if err != nil {
		return "", err
	}
	buffer := []byte(key)
	defer clear(buffer)
	if err := c.keys.Replace(ctx, buffer); err != nil {
		return "", err
	}
	return key, nil
}

func (c *agentAccessController) setKeyPresent(present bool) {
	c.mu.Lock()
	c.status.KeyPresent = present
	c.mu.Unlock()
}

// failWithShownKey ends a first «Включить» that failed with category after
// storing key, which the secure store then refused to delete, for example
// because it locked again or a prompt was denied. Rather than remember an
// unshown key and replace it later, which a restart would forget unless a
// new field were persisted, it shows key's connection command now, once, as
// «Новый ключ» does when its restart fails. The key is then an ordinary stored key: the preference stays on, so
// a restart, like the next «Включить», starts with it and shows no command
// again.
func (c *agentAccessController) failWithShownKey(category agentaccessv1.AgentAccessErrorCategory, key string) agentAccessResult {
	c.keepKeyHint(true)
	failed := c.fail(category)
	failed.ConnectionCommand = agentConnectionCommand(c.endpoint, key, false)
	return failed
}

// start binds the address, fills the verifier from the secure store, and
// serves the endpoint. It returns the failure category, if any. Once
// Shutdown has begun, which may happen while the secure store prompts, it
// serves nothing and reports INTERNAL.
func (c *agentAccessController) start(ctx context.Context) agentaccessv1.AgentAccessErrorCategory {
	listener, err := c.listen(c.address)
	if err != nil {
		return agentAccessAddressInUse
	}
	err = c.keys.WithKey(ctx, func(key []byte) error {
		_, err := c.verifier.SetKey(string(key))
		return err
	})
	if err != nil {
		_ = listener.Close()
		if errors.Is(err, mcp.ErrMalformedKey) {
			return agentAccessInternal
		}
		return agentAccessSecretCategory(err)
	}
	base, cancel := context.WithCancel(context.WithoutCancel(ctx))
	server := &http.Server{
		Handler:           c.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// WriteTimeout stays zero: listen streams stay open.
		BaseContext: func(net.Listener) context.Context { return base },
	}
	running := &agentListener{server: server, cancel: cancel, served: make(chan struct{})}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		_ = listener.Close()
		c.verifier.Revoke()
		return agentAccessInternal
	}
	go func() {
		defer close(running.served)
		_ = server.Serve(listener)
	}()
	c.listener = running
	c.listening = true
	c.status.State = agentAccessWaiting
	if c.status.OpenConnections > 0 {
		c.status.State = agentAccessConnected
	}
	c.status.ErrorCategory = agentAccessNoError
	c.status.Revision++
	c.mu.Unlock()
	return agentAccessNoError
}

// stop ends the endpoint and leaves the status in state. Admission ends
// first: the verifier refuses the key, no change the GM confirmed applies
// any longer, streams close, every request context ends, and the listener
// stops once its requests return. Only then are waiting confirmations
// withdrawn and long operations ended cancelled and forgotten, whether or
// not a listener ran, so nothing a request creates can outlive the stop and
// every earlier confirmation and task is unknown afterwards (FR-007). A
// request still running past the stop budget finds its context ended, and
// the agent registers nothing for it; the App refuses any change it makes
// once it holds the Overseer's command lock.
func (c *agentAccessController) stop(ctx context.Context, state agentaccessv1.AgentAccessState, category agentaccessv1.AgentAccessErrorCategory) {
	c.mu.Lock()
	c.listening = false
	c.status.State = state
	c.status.ErrorCategory = category
	c.status.Revision++
	running := c.listener
	c.listener = nil
	c.mu.Unlock()

	c.verifier.Revoke()
	c.service.HaltApplies()
	c.handler.CloseAll()
	if running != nil {
		c.shutdownListener(ctx, running)
	}
	c.service.WithdrawAll()
	c.service.Operations().ClearAll()
}

// shutdownListener ends the requests running serves and stops it within
// agentStopBudget, or sooner when ctx has an earlier deadline.
func (c *agentAccessController) shutdownListener(ctx context.Context, running *agentListener) {
	running.cancel()
	budget := agentStopBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline))
	}
	stopContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()
	if err := running.server.Shutdown(stopContext); err != nil {
		_ = running.server.Close()
	}
	<-running.served
}

// failWithoutKey ends a first «Включить» that leaves no key stored, or none
// known to exist. It saves the preference off again: a restart cannot honor
// «on» without a key, and would report KEY_MISSING instead of category, while
// only «Включить» creates a key, because only it shows the key's command
// (FR-001, FR-008).
// When that save fails, «on» stays stored without a key, and a preference
// that cannot be saved also stops the next «Включить»: it records category
// and reports the failure as INTERNAL.
func (c *agentAccessController) failWithoutKey(category agentaccessv1.AgentAccessErrorCategory) agentAccessResult {
	prefs := c.preferences()
	prefs.EnabledPreference = false
	if !c.savePreferences(prefs) {
		c.record(recordAgentAccessListenFailed, agentAccessCategoryName(category))
		return c.fail(agentAccessInternal)
	}
	return c.fail(category)
}

// fail leaves access off because of category, records it, and publishes.
func (c *agentAccessController) fail(category agentaccessv1.AgentAccessErrorCategory) agentAccessResult {
	c.mu.Lock()
	c.status.State = agentAccessFailed
	c.status.ErrorCategory = category
	c.status.Revision++
	c.mu.Unlock()
	c.record(recordAgentAccessListenFailed, agentAccessCategoryName(category))
	c.publish()
	return agentAccessResult{ErrorCategory: category, Status: c.Snapshot()}
}

// onStreamsChanged follows the open listen streams: the connections of
// FR-010.
func (c *agentAccessController) onStreamsChanged(open int) {
	c.mu.Lock()
	changed := c.status.OpenConnections != open
	c.status.OpenConnections = open
	if c.listening {
		state := agentAccessWaiting
		if open > 0 {
			state = agentAccessConnected
		}
		changed = changed || c.status.State != state
		c.status.State = state
	}
	if changed {
		c.status.Revision++
	}
	c.mu.Unlock()
	if changed {
		c.publish()
	}
}

// onRequest records the last admitted request. Its events are throttled to
// one per agentLastRequestInterval; a request inside the interval is
// published when it ends.
func (c *agentAccessController) onRequest(client agent.ClientInfo, at time.Time) {
	now := c.clock.Now()
	c.mu.Lock()
	c.status.LastRequest = at
	c.status.LastClient = agentClientDisplay(client)
	publishNow := false
	switch {
	case c.lastRequestPublished.IsZero() || now.Sub(c.lastRequestPublished) >= agentLastRequestInterval:
		c.lastRequestPublished = now
		publishNow = true
	case !c.requestPublishDue:
		c.requestPublishDue = true
		c.clock.AfterFunc(c.lastRequestPublished.Add(agentLastRequestInterval).Sub(now), c.publishLastRequest)
	}
	c.mu.Unlock()
	if publishNow {
		c.publish()
	}
}

func (c *agentAccessController) publishLastRequest() {
	c.mu.Lock()
	c.requestPublishDue = false
	c.lastRequestPublished = c.clock.Now()
	c.mu.Unlock()
	c.publish()
}

// publish sends the current status. Calls are serialized and each reads the
// status at its own time, so the last call always carries the latest status.
// Nothing is published once Shutdown has closed the controller (see markClosed).
func (c *agentAccessController) publish() {
	if c.publishf == nil {
		return
	}
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	c.mu.Lock()
	status, closed := c.status, c.closed
	c.mu.Unlock()
	if !closed {
		c.publishf(status)
	}
}

// record writes one agent.access.* record with "source": "claude", like the
// agent service's records. A failing sink loses the record and changes
// nothing else.
func (c *agentAccessController) record(event, category string) {
	if c.log == nil {
		return
	}
	defer func() { _ = recover() }()
	c.log.Log(context.Background(), event, map[string]any{"category": category, "source": recordAgentAccessSource})
}

// agentConnectionCommand returns the one-time Claude Code command (research
// R4). After a key replacement it first removes the old registration.
func agentConnectionCommand(endpoint, key string, replaced bool) string {
	add := fmt.Sprintf(`claude mcp add --transport http --scope user %s %s --header "Authorization: Bearer %s"`,
		agentServerName, endpoint, key)
	if !replaced {
		return add
	}
	return "claude mcp remove --scope user " + agentServerName + "\n" + add
}

// agentAccessSecretCategory maps a secure-store failure to its safe
// category.
func agentAccessSecretCategory(err error) agentaccessv1.AgentAccessErrorCategory {
	switch {
	case errors.Is(err, tunnelservice.ErrSecretStoreLocked):
		return agentAccessStoreLocked
	case errors.Is(err, tunnelservice.ErrSecretStoreDenied), errors.Is(err, tunnelservice.ErrSecretStoreUserCancelled):
		return agentAccessStoreDenied
	default:
		return agentAccessStoreUnavailable
	}
}

// agentAccessCategoryName returns the lowercase category name, for example
// "secret_store_locked", as records and the desktop bridge carry it.
func agentAccessCategoryName(category agentaccessv1.AgentAccessErrorCategory) string {
	if category == agentAccessNoError {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(category.String(), agentAccessCategoryPrefix))
}

// agentClientDisplay returns the self-reported client as "name version",
// without control characters and capped for display.
func agentClientDisplay(client agent.ClientInfo) string {
	text := strings.TrimSpace(strings.TrimSpace(client.Name) + " " + strings.TrimSpace(client.Version))
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > agentClientDisplayRunes {
		text = string(runes[:agentClientDisplayRunes])
	}
	return text
}
