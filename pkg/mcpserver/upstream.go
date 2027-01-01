package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
)

// UpstreamManager manages connections to upstream MCP servers.
type UpstreamManager struct {
	config                map[string]UpstreamConfig
	routing               []RoutingRule
	defaultUp             string
	allowPrivateUpstreams bool

	mu        sync.Mutex
	clients   map[string]*UpstreamClient
	idCounter atomic.Int64
	// unreadable holds the keys of services whose complete credential set the
	// host could not read just now (m.mu). See SetCredentialsUnreadable.
	unreadable map[string]bool

	// redact keeps upstream-supplied text out of errors and logs. See
	// SetRedactUpstreamText.
	redactOn atomic.Bool

	dispatchRecorder atomic.Pointer[DispatchRecorder]

	// closed is set by Close. A closed manager starts and adds nothing.
	closed atomic.Bool

	// inflight holds clients that a read loop has dialed to replace a dead
	// transport and not yet published, so Close can end them.
	inflight map[*UpstreamClient]struct{}

	// Tool names (see tool_names.go). viewMu guards nameStore and order and
	// serializes builds of the view; namesVer moves whenever the set of
	// services or their tools may have changed.
	viewMu     viewLock
	nameStore  ToolNameStore
	checked    *ToolCheckRecord                 // passed-check record (viewMu); see tool_names_checked.go
	clock      atomic.Pointer[func() time.Time] // nil: time.Now; see SetClock
	order      []string
	claimOrder func(ctx context.Context) (ClaimOrder, error)
	lastOrder  []string
	namesVer   atomic.Uint64
	viewPtr    atomic.Pointer[toolView]

	// answered holds the claim keys of services that gave a complete tool
	// list at least once in this process (viewMu).
	answered map[string]bool
	// refusedLogged is the last count of credential-bearing tools logged per
	// service, so a steady count is logged once (viewMu).
	refusedLogged map[string]int
	// waitLogged holds the wait pairs already logged (viewMu).
	waitLogged map[ToolWait]bool
	// runCtx is the context Start was given; retries use it.
	runCtx     context.Context
	retryEvery time.Duration // 0: defaultRetryEvery
	waitRetry  time.Duration // 0: viewWaitingRetry
	// seenLocal holds the claim keys already recorded as seen (viewMu).
	seenLocal map[string]bool
	// retrying and lastRetry keep the retry of absent or incomplete services
	// to one at a time, at most every retryEvery.
	retrying       atomic.Bool
	lastRetry      atomic.Int64
	retryMu        sync.Mutex
	retryWG        sync.WaitGroup
	transportEpoch transportEpoch
	epochSource    func() (context.Context, error)
}

// track registers a freshly dialed replacement client. It reports false when
// the old client or the manager was shut down already.
func (m *UpstreamManager) track(old, fresh *UpstreamClient, ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() || old.stopped(ctx) {
		return false
	}
	if m.inflight == nil {
		m.inflight = map[*UpstreamClient]struct{}{}
	}
	m.inflight[fresh] = struct{}{}
	return true
}

func (m *UpstreamManager) untrack(c *UpstreamClient) {
	m.mu.Lock()
	delete(m.inflight, c)
	m.mu.Unlock()
}

// SetRedactUpstreamText makes the manager and the transports it builds leave
// upstream-supplied text out of the errors they return and the logs they
// write: JSON-RPC error messages (the code is kept), response bodies, content
// types, event data, session ids, tool names and redirect or endpoint origins.
// Failures keep their kind and their HTTP status. Call it before Start. Off by
// default; when unset nothing changes. Safe to call at any time; connections
// already made keep the setting they were made with.
func (m *UpstreamManager) SetRedactUpstreamText(on bool) { m.redactOn.Store(on) }

// DispatchRecorder receives a copy of the final tools/call message before it
// is sent upstream. An error stops the send. Calls may run concurrently.
type DispatchRecorder interface {
	BeforeRelease(ctx context.Context, msg []byte) error
}

// SetDispatchRecorder sets the recorder for tools/call requests. Nil removes it.
func (m *UpstreamManager) SetDispatchRecorder(r DispatchRecorder) {
	if r == nil {
		m.dispatchRecorder.Store(nil)
		return
	}
	m.dispatchRecorder.Store(&r)
}

// redacting reports whether upstream-supplied text is kept out of errors and
// logs.
func (m *UpstreamManager) redacting() bool { return m.redactOn.Load() }

// UpstreamClient wraps a transport to an upstream MCP server
// with request/response correlation.
type UpstreamClient struct {
	name      string
	transport Transport
	pending   sync.Map // id (string) -> chan *Response
	tools     []json.RawMessage
	toolNames []string
	ready     bool

	// complete says tools is a complete list (every page was read). A client
	// whose discovery was cut short keeps the last complete list of the
	// service (inherit), or none.
	toolsMu  sync.Mutex
	complete bool
	// claimKey is ServiceKey of the config the client was made from.
	claimKey string
	epoch    transportEpoch

	// closed is set before the manager closes the transport on purpose, so
	// readLoop treats the read error that follows as the end of the client
	// and does not reconnect.
	closed atomic.Bool

	// doneCh is closed by shutdown so a read loop waiting out a reconnect
	// backoff wakes at once instead of sleeping on and dialing again.
	doneInit  sync.Once
	doneClose sync.Once
	doneCh    chan struct{}
	closeErr  error
}

// done returns a channel that is closed when the client is shut down.
func (c *UpstreamClient) done() <-chan struct{} {
	c.doneInit.Do(func() { c.doneCh = make(chan struct{}) })
	return c.doneCh
}

// shutdown closes the client's transport on purpose.
func (c *UpstreamClient) shutdown() error {
	c.closed.Store(true)
	c.done()
	c.doneClose.Do(func() {
		close(c.doneCh)
		c.closeErr = c.transport.Close()
	})
	return c.closeErr
}

// waitBackoff waits d and reports whether the caller may go on: false when the
// context ended or the client was shut down during the wait (or before it).
func (c *UpstreamClient) waitBackoff(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil || c.closed.Load() {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
		return false
	case <-c.done():
		return false
	}
	return ctx.Err() == nil && !c.closed.Load()
}

// stopped reports whether the client must not dial, publish or log any more.
func (c *UpstreamClient) stopped(ctx context.Context) bool {
	return ctx.Err() != nil || c.closed.Load()
}

// NewUpstreamManager creates a new upstream manager.
func NewUpstreamManager(config map[string]UpstreamConfig, routing []RoutingRule, defaultUpstream string, allowPrivateUpstreams ...bool) *UpstreamManager {
	allowPrivate := len(allowPrivateUpstreams) > 0 && allowPrivateUpstreams[0]
	return &UpstreamManager{
		config:                copyUpstreamConfigs(config),
		routing:               copyRoutingRules(routing),
		defaultUp:             defaultUpstream,
		allowPrivateUpstreams: allowPrivate,
		clients:               make(map[string]*UpstreamClient),
	}
}

// Start launches all upstream connections and discovers tools.
func (m *UpstreamManager) Start(ctx context.Context) error {
	if m.closed.Load() {
		return fmt.Errorf("upstream manager is closed")
	}
	m.viewMu.Lock()
	m.runCtx = ctx
	m.viewMu.Unlock()
	if m.epochSource != nil && m.transportEpoch.check() != nil {
		return nil // local tools still start; an allowed lookup can retry later
	}
	// The first retry of a service that did not answer comes one interval
	// after Start, not at once.
	m.lastRetry.Store(time.Now().UnixNano())
	// The manager writes its config (AddUpstream, RemoveUpstream), so every
	// read of it holds m.mu. Start works from a copy taken under the lock.
	startCfg := m.configSnapshot()
	if len(startCfg) <= 1 {
		// Single upstream — sequential (no goroutine overhead)
		for name, cfg := range startCfg {
			if err := m.startOne(ctx, name, cfg); err != nil {
				if m.epochSource != nil && m.transportEpoch.check() != nil {
					return nil
				}
				return err
			}
		}
		m.toolView()
		return nil
	}

	// Multiple upstreams — connect in parallel for faster tool discovery
	type result struct {
		name   string
		client *UpstreamClient
		err    error
	}
	results := make(chan result, len(startCfg))

	for name, cfg := range startCfg {
		go func(n string, c UpstreamConfig) {
			client, err := m.connect(ctx, n, c)
			if err != nil {
				results <- result{n, nil, fmt.Errorf("upstream %q: %w", n, err)}
				return
			}
			go m.readLoop(ctx, client)
			if err := m.initializeUpstream(ctx, client); err != nil {
				client.shutdown()
				results <- result{n, nil, fmt.Errorf("upstream %q initialize: %w", n, err)}
				return
			}
			if err := m.discoverTools(ctx, client); err != nil {
				client.shutdown()
				results <- result{n, nil, fmt.Errorf("upstream %q tools/list: %w", n, err)}
				return
			}
			results <- result{n, client, nil}
		}(name, cfg)
	}

	var firstErr error
	for i := 0; i < len(startCfg); i++ {
		r := <-results
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			log.Error().Err(r.err).Str("upstream", r.name).Msg("upstream connect failed (parallel)")
			continue
		}
		m.mu.Lock()
		if m.closed.Load() || r.client.closed.Load() {
			m.mu.Unlock()
			r.client.shutdown()
			continue
		}
		m.clients[r.name] = r.client
		m.mu.Unlock()
		m.namesVer.Add(1)
		m.logConnected(r.name, r.client)
	}

	// Fail only if ALL upstreams failed; partial success is OK
	m.mu.Lock()
	connected := len(m.clients)
	m.mu.Unlock()
	if connected == 0 && firstErr != nil {
		if m.epochSource != nil && m.transportEpoch.check() != nil {
			return nil
		}
		return firstErr
	}
	// Settle every tool name now, from the full set of services, so that a
	// name is never decided by which service happened to answer first.
	m.toolView()
	return nil
}

// startOne connects a single upstream sequentially (connect → init → discover).
func (m *UpstreamManager) startOne(ctx context.Context, name string, cfg UpstreamConfig) error {
	client, err := m.connect(ctx, name, cfg)
	if err != nil {
		return fmt.Errorf("upstream %q: %w", name, err)
	}
	m.mu.Lock()
	if m.closed.Load() || client.closed.Load() {
		m.mu.Unlock()
		_ = client.shutdown()
		return context.Canceled
	}
	m.clients[name] = client
	m.mu.Unlock()

	go m.readLoop(ctx, client)

	// A start that fails leaves nothing behind: the transport is closed on
	// purpose, so its read loop ends instead of reconnecting with the
	// upstream's credentials, and the client is not kept.
	fail := func(err error) error {
		m.mu.Lock()
		if m.clients[name] == client {
			delete(m.clients, name)
		}
		m.mu.Unlock()
		client.shutdown()
		return err
	}
	if err := m.initializeUpstream(ctx, client); err != nil {
		return fail(fmt.Errorf("upstream %q initialize: %w", name, err))
	}
	if err := m.discoverTools(ctx, client); err != nil {
		return fail(fmt.Errorf("upstream %q tools/list: %w", name, err))
	}

	m.namesVer.Add(1)
	m.logConnected(name, client)
	return nil
}

// serviceLabel is the service's display name, else its key.
func (m *UpstreamManager) serviceLabel(name string) string {
	m.mu.Lock()
	cfg := m.config[name]
	m.mu.Unlock()
	if l := strings.TrimSpace(cfg.DisplayName); l != "" {
		return l
	}
	return name
}

// connectionCounts is how many of the client's tools are listed and how many
// are left out because their name or description holds one of the service's
// credentials. It counts; it names nothing.
func (m *UpstreamManager) connectionCounts(name string, client *UpstreamClient) (listed, refused int) {
	m.mu.Lock()
	cfg := m.config[name]
	m.mu.Unlock()
	secrets := credentialValues(cfg)
	tools, _ := client.listState()
	seen := map[string]bool{}
	for _, raw := range tools {
		var t struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if json.Unmarshal(raw, &t) != nil || t.Name == "" || seen[t.Name] || IsReservedAgentToolName(t.Name) {
			continue
		}
		seen[t.Name] = true
		if holdsSecret(secrets, t.Name, t.Description) {
			refused++
			continue
		}
		listed++
	}
	return listed, refused
}

// logConnected logs a successful connect: the service's display name and two
// counts. Never a tool name or a description: they come from the upstream, and
// a refused one may hold a credential.
func (m *UpstreamManager) logConnected(name string, client *UpstreamClient) {
	listed, refused := m.connectionCounts(name, client)
	log.Info().Str("service", m.serviceLabel(name)).Int("listed", listed).Int("refused", refused).Msg("upstream connected")
}

func (m *UpstreamManager) connect(ctx context.Context, name string, cfg UpstreamConfig) (*UpstreamClient, error) {
	epoch := m.transportEpoch
	if m.epochSource != nil {
		var err error
		if epoch.ctx, err = m.epochSource(); err != nil {
			return nil, err
		}
	}
	if err := epoch.check(); err != nil {
		return nil, err
	}
	// Refused here too, for an upstream added without LoadConfig.
	if cfg.ForwardCallerToken {
		return nil, errForwardCallerToken
	}
	var c *UpstreamClient
	var err error
	switch cfg.Transport {
	case "stdio":
		c, err = m.connectStdio(name, cfg, epoch)
	case "sse":
		c, err = m.connectSSE(ctx, name, cfg, epoch)
	case "http", "streamable":
		c, err = m.connectStreamable(ctx, name, cfg, epoch)
	default:
		return nil, fmt.Errorf("unknown transport %q", cfg.Transport)
	}
	if c != nil {
		c.claimKey = ServiceKey(cfg)
		c.epoch = epoch
		m.watchClientEpoch(c)
	}
	return c, err
}

func (m *UpstreamManager) connectSSE(ctx context.Context, name string, cfg UpstreamConfig, epoch transportEpoch) (*UpstreamClient, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("url is required for SSE transport")
	}

	transport := NewSSETransport(cfg.URL, cfg.Headers, cfg.TLSSkipVerify, m.allowPrivateUpstreams)
	transport.transportEpoch = epoch
	transport.SetRedactUpstreamText(m.redacting())

	connectCtx := ctx
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		connectCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}

	if err := transport.Connect(connectCtx); err != nil {
		transport.Close()
		return nil, wrapUpstreamError("SSE connect to", cfg.URL, err)
	}

	return &UpstreamClient{
		name:      name,
		transport: transport,
	}, nil
}

func (m *UpstreamManager) connectStreamable(ctx context.Context, name string, cfg UpstreamConfig, epoch transportEpoch) (*UpstreamClient, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("url is required for streamable HTTP transport")
	}

	transport := NewStreamableHTTPTransport(cfg.URL, cfg.Headers, cfg.TLSSkipVerify, m.allowPrivateUpstreams)
	transport.transportEpoch = epoch
	transport.SetRedactUpstreamText(m.redacting())

	connectCtx := ctx
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		connectCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}

	if err := transport.Connect(connectCtx); err != nil {
		transport.Close()
		return nil, wrapUpstreamError("streamable HTTP connect to", cfg.URL, err)
	}

	return &UpstreamClient{
		name:      name,
		transport: transport,
	}, nil
}

func (m *UpstreamManager) connectStdio(name string, cfg UpstreamConfig, epoch transportEpoch) (*UpstreamClient, error) {
	if len(cfg.Command) == 0 {
		return nil, fmt.Errorf("command is required for stdio transport")
	}

	cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
	if epoch.ctx != nil {
		cmd = leasedCommand(epoch.ctx, cfg.Command[0], cfg.Command[1:]...)
	}

	// Least privilege: the base list, the names the configuration passes
	// through and its own env map. Nothing else of the proxy's environment.
	cmd.Env = stdioEnv(cfg, os.LookupEnv)

	// Stderr goes to our stderr for debugging
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start command %v: %w", cfg.Command, err)
	}

	transport := NewProcessTransport(stdin, stdout, stdin, cmd)
	transport.transportEpoch = epoch

	return &UpstreamClient{
		name:      name,
		transport: transport,
	}, nil
}

// readLoop continuously reads responses from an upstream and dispatches them.
// If the upstream process dies, it attempts to respawn (stdio only).
func (m *UpstreamManager) readLoop(ctx context.Context, client *UpstreamClient) {
	for {
		incoming, err := readUpstreamMessage(ctx, client.transport)
		if err != nil {
			if ctx.Err() != nil || client.closed.Load() {
				return // context cancelled or client closed on purpose: clean shutdown
			}
			log.Error().Err(err).Str("upstream", client.name).Msg("upstream read error")

			// Attempt respawn for stdio upstreams
			published := false
			m.mu.Lock()
			cfg, hasCfg := m.config[client.name]
			m.mu.Unlock()
			if hasCfg && cfg.Transport == "stdio" {
				published = m.reconnect(ctx, client, "respawning upstream", "upstream respawned successfully", "respawn",
					func() (*UpstreamClient, error) { return m.connect(ctx, client.name, cfg) })
			} else if hasCfg && (cfg.Transport == "sse" || cfg.Transport == "http" || cfg.Transport == "streamable") {
				// Reconnect SSE/streamable upstreams with backoff
				published = m.reconnect(ctx, client, "reconnecting upstream", "upstream reconnected successfully", "reconnect",
					func() (*UpstreamClient, error) { return m.connect(ctx, client.name, cfg) })
			} else {
				return
			}
			// Published: the replacement's own read loop owns the upstream
			// now. Not published: nothing more to do for a client that was
			// closed; otherwise keep reading what is left of this one.
			if published || client.stopped(ctx) {
				return
			}
			continue
		}

		msg := incoming.raw
		_, resp, err := ParseMessage(msg)
		if err != nil {
			if m.redacting() {
				log.Debug().Str("upstream", client.name).Msg("unparseable upstream message")
			} else {
				log.Debug().Err(err).Str("upstream", client.name).Msg("unparseable upstream message")
			}
			continue
		}

		if resp == nil {
			// Upstream sent a request/notification to us (e.g., tools/list_changed)
			// For now, log and ignore. Future: propagate to client.
			if m.redacting() {
				log.Debug().Str("upstream", client.name).Msg("upstream notification")
			} else {
				log.Debug().RawJSON("msg", msg).Str("upstream", client.name).Msg("upstream notification")
			}
			continue
		}

		// Dispatch response to waiting caller
		idStr := string(resp.ID)
		if ch, ok := client.pending.LoadAndDelete(idStr); ok {
			if resp.Error != nil {
				// With a unique exact version member and no case aliases, the
				// decoded version necessarily came from that member.
				resp.UpstreamErrorOnlyV2 = resp.JSONRPC == "2.0" && upstreamErrorOnlyV2(msg)
				resp.UpstreamErrorOnlyV2Complete = incoming.complete && upstreamReplyEnvelope(msg, "error")
			}
			resp.UpstreamResultOnlyV2 = incoming.complete && resp.Error == nil &&
				upstreamReplyEnvelope(msg, "result")
			ch.(chan *Response) <- resp
		} else {
			if m.redacting() {
				log.Debug().Str("upstream", client.name).Msg("orphan response")
			} else {
				log.Debug().RawJSON("id", resp.ID).Str("upstream", client.name).Msg("orphan response")
			}
		}
	}
}

// Scan top-level names before duplicates could be lost in a map. The caller
// checks the decoded version and error; this scan only supplies provenance.
func upstreamErrorOnlyV2(msg json.RawMessage) bool {
	const space = " 	\n\r"
	msg = bytes.TrimLeft(msg, space)
	if len(msg) == 0 || msg[0] != '{' || !json.Valid(msg) {
		return false
	}
	// Validation guarantees each delimiter used below. Only escaped keys need
	// decoding; values are skipped in place, regardless of their size.
	rest := bytes.TrimLeft(msg[1:], space)
	var seenVersion, seenError bool
	for rest[0] != '}' {
		end := endUpstreamString(rest)
		key := rest[1 : end-1]
		name := string(key)
		if bytes.IndexByte(key, '\\') >= 0 {
			if json.Unmarshal(rest[:end], &name) != nil {
				return false
			}
		}
		switch {
		case name == "jsonrpc":
			if seenVersion {
				return false
			}
			seenVersion = true
		case name == "error":
			if seenError {
				return false
			}
			seenError = true
		case strings.EqualFold(name, "result"), strings.EqualFold(name, "jsonrpc"), strings.EqualFold(name, "error"):
			return false
		}
		rest = bytes.TrimLeft(rest[end:], space)[1:] // skip colon
		rest = rest[scanUpstreamValue(rest):]
		if rest[0] == '}' {
			break
		}
		rest = bytes.TrimLeft(rest[1:], space) // skip comma
	}
	return seenVersion && seenError
}

// endUpstreamString returns the offset just after a validated JSON string.
func endUpstreamString(b []byte) int {
	for i := 1; ; {
		i += bytes.IndexAny(b[i:], "\"\\")
		if b[i] == '"' {
			return i + 1
		}
		i += 2 // the escape introducer and its following byte
	}
}

// scanUpstreamValue finds the delimiter after a validated top-level value.
func scanUpstreamValue(b []byte) int {
	depth := 0
	for i := 0; ; i++ {
		switch b[i] {
		case '"':
			i += endUpstreamString(b[i:]) - 1
		case '{', '[':
			depth++
		case '}', ']', ',':
			if depth == 0 {
				return i
			}
			if b[i] != ',' {
				depth--
			}
		}
	}
}

// reconnect replaces client's dead transport with a new client, trying up to
// five times with a growing backoff, and reports whether a replacement was
// published. It never dials, initializes or publishes once the client was shut
// down or ctx ended: the closed flag is read after every backoff wait,
// immediately before each dial, and again, under the manager's lock,
// immediately before the new client is published. The wait itself ends as soon
// as the client is shut down. A client made after that point is closed, not
// kept.
//
// The replacement has a read loop of its own from the moment it is dialed
// (nothing else reads its transport, and initialization waits for a reply);
// once it is published the calling loop ends and the replacement's loop owns
// the upstream.
func (m *UpstreamManager) reconnect(ctx context.Context, client *UpstreamClient, startMsg, okMsg, failPrefix string, dial func() (*UpstreamClient, error)) bool {
	for attempt := 1; attempt <= 5; attempt++ {
		if client.stopped(ctx) {
			return false
		}
		backoff := time.Duration(attempt) * 2 * time.Second
		log.Info().Str("upstream", client.name).Int("attempt", attempt).
			Dur("backoff", backoff).Msg(startMsg)
		if !client.waitBackoff(ctx, backoff) {
			return false
		}

		newClient, err := dial()
		if err != nil {
			log.Error().Err(err).Str("upstream", client.name).Msg(failPrefix + " connect failed")
			continue
		}
		// Track the new client so Close can end it while it initializes, and
		// refuse it if the manager or the client was closed in the meantime.
		if !m.track(client, newClient, ctx) {
			newClient.shutdown()
			return false
		}
		go m.readLoop(ctx, newClient)

		// The handshake ends as soon as either client is shut down (Close,
		// RemoveUpstream), not when its HTTP round trip happens to finish.
		hctx, endHandshake := context.WithCancel(ctx)
		stopWatch := make(chan struct{})
		go func() {
			select {
			case <-newClient.done():
			case <-client.done():
			case <-stopWatch:
			}
			endHandshake()
		}()
		finish := func() { close(stopWatch); endHandshake() }

		if err := m.initializeUpstream(hctx, newClient); err != nil {
			finish()
			if client.stopped(ctx) || newClient.closed.Load() {
				m.untrack(newClient)
				newClient.shutdown()
				return false
			}
			log.Error().Err(err).Str("upstream", client.name).Msg(failPrefix + " initialize failed")
			m.untrack(newClient)
			newClient.shutdown()
			continue
		}
		if err := m.discoverTools(hctx, newClient); err != nil {
			finish()
			if client.stopped(ctx) || newClient.closed.Load() {
				m.untrack(newClient)
				newClient.shutdown()
				return false
			}
			log.Error().Err(err).Str("upstream", client.name).Msg(failPrefix + " discover failed")
			m.untrack(newClient)
			newClient.shutdown()
			continue
		}
		finish()

		m.mu.Lock()
		delete(m.inflight, newClient)
		cur, registered := m.clients[client.name]
		if client.stopped(ctx) || newClient.closed.Load() || m.closed.Load() || (registered && cur != client) {
			m.mu.Unlock()
			newClient.shutdown()
			return false
		}
		newClient.inherit(client)
		m.clients[client.name] = newClient
		m.mu.Unlock()
		m.namesVer.Add(1)
		client.shutdown() // the dead transport

		listed, refused := m.connectionCounts(client.name, newClient)
		log.Info().Str("service", m.serviceLabel(client.name)).Int("listed", listed).Int("refused", refused).
			Msg(okMsg)
		return true
	}
	return false
}

// sendRequest sends a JSON-RPC request to an upstream and waits for the response.
func (m *UpstreamManager) sendRequest(ctx context.Context, client *UpstreamClient, method string, params json.RawMessage, timeout time.Duration) (*Response, error) {
	if err := client.epoch.check(); err != nil {
		return nil, err
	}
	id := m.idCounter.Add(1)
	idJSON, _ := json.Marshal(id)

	// The caller's token stays with the proxy: no upstream receives it.
	params = outboundParams(params)

	req := Request{
		JSONRPC: "2.0",
		ID:      idJSON,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	if method == MethodToolsCall {
		var recorder DispatchRecorder
		if r := m.dispatchRecorder.Load(); r != nil {
			recorder = *r
		}
		if err := CheckToolFrameRelease(ctx, data, recorder); err != nil {
			return nil, err
		}
	}

	// Register response channel
	ch := make(chan *Response, 1)
	client.pending.Store(string(idJSON), ch)
	defer client.pending.Delete(string(idJSON))

	// Send
	if arm, _ := ctx.Value(toolSendArmKey{}).(func(context.Context, json.RawMessage) error); method == MethodToolsCall && arm != nil {
		if err := arm(ctx, params); err != nil {
			return nil, err
		}
	}
	if err := client.transport.WriteMessage(ctx, data); err != nil {
		return nil, fmt.Errorf("write to upstream: %w", err)
	}

	// Wait for response
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case resp := <-ch:
		return resp, nil
	case <-timer.C:
		return nil, fmt.Errorf("upstream timeout after %v", timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-client.epoch.done():
		// A frame may already have left; the caller's dispatch record, not
		// this interruption, establishes whether its outcome is unknown.
		return nil, context.Canceled
	}
}

// sendNotification sends a JSON-RPC notification (no ID, no response expected).
func (m *UpstreamManager) sendNotification(ctx context.Context, client *UpstreamClient, method string, params json.RawMessage) error {
	req := Request{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return client.transport.WriteMessage(ctx, data)
}

func (m *UpstreamManager) initializeUpstream(ctx context.Context, client *UpstreamClient) error {
	params, _ := json.Marshal(map[string]interface{}{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]interface{}{},
		"clientInfo": map[string]string{
			"name":    "satgate-mcp-proxy",
			"version": "0.1.0",
		},
	})

	resp, err := m.sendRequest(ctx, client, MethodInitialize, params, 30*time.Second)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		if m.redacting() {
			return fmt.Errorf("initialize error: server returned a JSON-RPC error (code %d)", resp.Error.Code)
		}
		return fmt.Errorf("initialize error: %s", resp.Error.Message)
	}

	// Send initialized notification
	if err := m.sendNotification(ctx, client, MethodInitialized, nil); err != nil {
		return fmt.Errorf("initialized notification: %w", err)
	}

	client.ready = true
	return nil
}

// maxToolListPages bounds how many pages of tools/list one discovery reads.
const maxToolListPages = 50

// discoverTools reads every page of the upstream's tools/list. A failure on
// the first page is an error. After that the list may stop short (the page cap,
// a cursor the upstream repeated, an error on a later page): the client then
// has no new complete list and keeps the last complete list of its service, if
// it inherits one (see inherit). Tool names are chosen only from complete
// lists (tool_names.go).
func (m *UpstreamManager) discoverTools(ctx context.Context, client *UpstreamClient) error {
	var all []json.RawMessage
	cursor := ""
	seenCursor := map[string]bool{}
	complete := false
	for page := 1; page <= maxToolListPages; page++ {
		var params json.RawMessage
		if cursor != "" {
			params, _ = json.Marshal(map[string]string{"cursor": cursor})
		}
		resp, err := m.sendRequest(ctx, client, MethodToolsList, params, 30*time.Second)
		if err == nil && resp.Error != nil {
			if m.redacting() {
				err = fmt.Errorf("tools/list error: server returned a JSON-RPC error (code %d)", resp.Error.Code)
			} else {
				err = fmt.Errorf("tools/list error: %s", resp.Error.Message)
			}
		}
		var result struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err == nil {
			if jerr := json.Unmarshal(resp.Result, &result); jerr != nil {
				if m.redacting() {
					err = fmt.Errorf("parse tools/list result: reply could not be parsed")
				} else {
					err = fmt.Errorf("parse tools/list result: %w", jerr)
				}
			}
		}
		if err != nil {
			if page == 1 {
				return err
			}
			log.Warn().Str("upstream", client.name).Int("page", page).
				Msg("tool names: a later page of tools/list failed; the last complete list is kept")
			break
		}
		all = append(all, result.Tools...)
		if result.NextCursor == "" {
			complete = true
			break
		}
		if seenCursor[result.NextCursor] {
			log.Warn().Str("upstream", client.name).Int("page", page).
				Msg("tool names: tools/list repeated a cursor; the last complete list is kept")
			break
		}
		seenCursor[result.NextCursor] = true
		cursor = result.NextCursor
		if page == maxToolListPages {
			log.Warn().Str("upstream", client.name).Int("pages", page).
				Msg("tool names: tools/list has more pages than the limit; the last complete list is kept")
		}
	}
	if !complete {
		return nil
	}
	names := make([]string, 0, len(all))
	for _, t := range all {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(t, &tool); err == nil && tool.Name != "" {
			names = append(names, tool.Name)
		}
	}
	client.toolsMu.Lock()
	client.tools = all
	client.toolNames = names
	client.complete = true
	client.toolsMu.Unlock()
	return nil
}

// listState returns the client's complete list, if it has one.
func (c *UpstreamClient) listState() ([]json.RawMessage, bool) {
	c.toolsMu.Lock()
	defer c.toolsMu.Unlock()
	if !c.complete {
		return nil, false
	}
	return append([]json.RawMessage(nil), c.tools...), true
}

// inherit gives a client whose own discovery was not complete the last
// complete list of the client it replaces, when both are the same service.
func (c *UpstreamClient) inherit(old *UpstreamClient) {
	if c == nil || old == nil || old == c || old.claimKey != c.claimKey {
		return
	}
	tools, ok := old.listState()
	if !ok {
		return
	}
	c.toolsMu.Lock()
	defer c.toolsMu.Unlock()
	if c.complete {
		return
	}
	c.tools = tools
	c.toolNames = c.toolNames[:0]
	for _, t := range tools {
		var tool struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(t, &tool) == nil && tool.Name != "" {
			c.toolNames = append(c.toolNames, tool.Name)
		}
	}
	c.complete = true
}

// ResolveUpstream returns the upstream client for a tool name an agent sees.
// It reads the same view AllTools lists (see tool_names.go): a name that is not
// listed, whatever its case, spacing or any routing pattern, reaches nothing.
func (m *UpstreamManager) ResolveUpstream(toolName string) (*UpstreamClient, error) {
	e, err := m.resolveTool(toolName)
	if err != nil {
		return nil, err
	}
	return e.client, nil
}

func (m *UpstreamManager) resolveTool(toolName string) (*toolEntry, error) {
	v := m.toolView()
	if e := v.byName[toolName]; e != nil {
		return e, nil
	}
	if v.unavailable {
		// Some service's tools are not all in yet. The name may be one of
		// them. Say so; never send it anywhere.
		return nil, fmt.Errorf("%s", ToolsNotAvailableYetMessage)
	}
	return nil, fmt.Errorf("no upstream found for tool %q", toolName)
}

// AllTools returns the tools agents see: one entry per name, each name unique
// (without regard to case) and accepted by agent apps. See tool_names.go.
//
// The list has one time budget, ListBudget; AllToolsContext takes the
// caller's own (see tool_names_view.go).
func (m *UpstreamManager) AllTools() []json.RawMessage {
	return m.AllToolsContext(context.Background())
}

// AllToolsContext is AllTools under ListBudget, or the deadline of ctx if that
// is sooner. The budget covers the wait for the view lock and
// every build of the view. When it is used up the list is what is safe: the
// current view if it is complete and valid, otherwise no tools. ctx ending
// before the deadline also ends the wait for the view lock; it does not
// cancel a build that other lists share.
func (m *UpstreamManager) AllToolsContext(ctx context.Context) []json.RawMessage {
	return append([]json.RawMessage(nil), m.listView(ctx).tools...)
}

// ForwardToolCall sends a tools/call to the service that owns the listed name,
// under the tool's own name at that service.
func (m *UpstreamManager) ForwardToolCall(ctx context.Context, toolName string, params json.RawMessage, timeout time.Duration) (*Response, error) {
	NoteDispatchAttempt(ctx)
	e, err := m.resolveTool(toolName)
	if err != nil {
		return nil, err
	}
	if required, _ := ctx.Value(requiredToolClientKey{}).(*toolEntry); required != nil &&
		(required.client != e.client || required.service != e.service || required.original != e.original || required.exposed != e.exposed) {
		return nil, ErrToolTableUnavailable
	}
	if e.exposed != e.original {
		// Backstop for rule 7 (see tool_names_gate.go): a token with money
		// rules never reaches a renamed tool its rules do not name, even if
		// the caller installed no gate.
		if err := RenamedToolRefusal(TokenInfoFromContext(ctx), e.exposed); err != nil {
			return nil, err
		}
		if params, err = renameCallParams(params, e.original); err != nil {
			return nil, err
		}
	}
	return m.sendRequest(ctx, e.client, MethodToolsCall, params, timeout)
}

type requiredToolClientKey struct{}

// PinToolClient binds a follow-on call to the listed tool's current client.
func (m *UpstreamManager) PinToolClient(ctx context.Context, tool string, origin ToolOrigin) (func(context.Context) context.Context, error) {
	p := m.listView(ctx).byName[tool]
	if ctx.Err() != nil || p == nil || p.client == nil || origin.Err != nil || !origin.Listed || p.service != origin.Service || p.original != origin.Original {
		return nil, ErrToolTableUnavailable
	}
	return func(c context.Context) context.Context { return context.WithValue(c, requiredToolClientKey{}, p) }, nil
}

type toolSendArmKey struct{}

// WithToolSendArm runs a host's durable dispatch fence on the final params,
// after route selection and prepared-frame validation but before any write.
func WithToolSendArm(ctx context.Context, arm func(context.Context, json.RawMessage) error) context.Context {
	return context.WithValue(ctx, toolSendArmKey{}, arm)
}

// CallSiblingTool calls a listed sibling using the same connected client as
// parent, not whichever service happens to own the sibling's plain name.
// The host must authorize the internal read and provide a fresh context with
// only its own deadline/cancellation, not the agent's dispatch or authority.
// The returned binder pins any ensuing ForwardToolCall to the checked client.
func (m *UpstreamManager) CallSiblingTool(ctx context.Context, parent string, origin ToolOrigin, sibling string, args json.RawMessage) (*Response, func(context.Context) context.Context, error) {
	v := m.listView(ctx)
	p := v.byName[parent]
	if p == nil || p.client == nil || origin.Err != nil || !origin.Listed || p.service != origin.Service || p.original != origin.Original {
		return nil, nil, ErrToolTableUnavailable
	}
	if required, _ := ctx.Value(requiredToolClientKey{}).(*toolEntry); required != nil &&
		(required.client != p.client || required.service != p.service || required.original != p.original || required.exposed != p.exposed) {
		return nil, nil, ErrToolTableUnavailable
	}
	var match *toolEntry
	for _, e := range v.entries {
		if e.client == p.client && e.service == p.service && e.original == sibling {
			if match != nil {
				return nil, nil, ErrToolTableUnavailable
			}
			match = e
		}
	}
	if match == nil || ctx.Err() != nil {
		return nil, nil, ErrToolTableUnavailable
	}
	params, err := json.Marshal(struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"arguments"`
	}{match.original, args})
	if err != nil {
		return nil, nil, err
	}
	resp, err := m.sendRequest(ctx, p.client, MethodToolsCall, params, 0)
	if err != nil {
		return nil, nil, err
	}
	return resp, func(ctx context.Context) context.Context {
		return context.WithValue(ctx, requiredToolClientKey{}, p)
	}, nil
}

// hasDefaultUpstream reports whether ForwardRequest has a service to send to.
func (m *UpstreamManager) hasDefaultUpstream() bool {
	m.mu.Lock()
	_, ok := m.clients[m.defaultUp]
	_, configured := m.config[m.defaultUp]
	m.mu.Unlock()
	if !ok && configured && m.epochSource != nil && m.transportEpoch.check() == nil {
		m.kickRetry()
	}
	return ok
}

// ForwardRequest sends an arbitrary request to the default upstream.
func (m *UpstreamManager) ForwardRequest(ctx context.Context, method string, params json.RawMessage, timeout time.Duration) (*Response, error) {
	m.mu.Lock()
	client, ok := m.clients[m.defaultUp]
	m.mu.Unlock()
	if !ok {
		if m.epochSource != nil {
			m.hasDefaultUpstream() // schedule discovery, never replay this request
		}
		return nil, fmt.Errorf("no default upstream configured")
	}
	return m.sendRequest(ctx, client, method, params, timeout)
}

// AddUpstream connects a new upstream at runtime (live reload).
// If an upstream with the same name already exists, it is replaced.
func (m *UpstreamManager) AddUpstream(ctx context.Context, name string, cfg UpstreamConfig) error {
	return m.addUpstream(ctx, name, cfg, false)
}

// addUpstream is AddUpstream. With onlyIfConfigured it is a retry of a
// configured service: it does nothing if the service was removed, changed, or
// connected by someone else while it connected.
func (m *UpstreamManager) addUpstream(ctx context.Context, name string, cfg UpstreamConfig, onlyIfConfigured bool) error {
	if m.closed.Load() {
		return fmt.Errorf("upstream manager is closed")
	}
	client, err := m.connect(ctx, name, cfg)
	if err != nil {
		return fmt.Errorf("connect upstream %q: %w", name, err)
	}

	// Start read loop
	go m.readLoop(ctx, client)

	// Initialize
	if err := m.initializeUpstream(ctx, client); err != nil {
		client.shutdown()
		return fmt.Errorf("initialize upstream %q: %w", name, err)
	}

	// Discover tools
	if err := m.discoverTools(ctx, client); err != nil {
		client.shutdown()
		return fmt.Errorf("discover tools for %q: %w", name, err)
	}

	// Swap into clients map (close old if replacing). A manager closed while
	// this upstream was connecting keeps nothing.
	m.mu.Lock()
	if m.closed.Load() || client.closed.Load() {
		m.mu.Unlock()
		client.shutdown()
		return fmt.Errorf("upstream manager is closed")
	}
	if onlyIfConfigured {
		cur, ok := m.config[name]
		if !ok || cur.URL != cfg.URL || cur.NameKey != cfg.NameKey || m.clients[name] != nil {
			m.mu.Unlock()
			client.shutdown()
			return fmt.Errorf("upstream %q changed while it connected", name)
		}
	}
	if old, exists := m.clients[name]; exists {
		client.inherit(old)
		old.shutdown()
	}
	m.clients[name] = client
	m.config[name] = copyUpstreamConfig(cfg)
	m.mu.Unlock()
	m.namesVer.Add(1)

	m.logAdded(name, client)
	return nil
}

// logAdded logs a live-added upstream: display name and counts only.
func (m *UpstreamManager) logAdded(name string, client *UpstreamClient) {
	listed, refused := m.connectionCounts(name, client)
	log.Info().Str("service", m.serviceLabel(name)).Int("listed", listed).Int("refused", refused).Msg("upstream added (live)")
}

// RemoveUpstream disconnects and removes an upstream at runtime.
func (m *UpstreamManager) RemoveUpstream(name string) error {
	m.mu.Lock()
	client, exists := m.clients[name]
	if !exists {
		// A service that is configured but never connected (it did not
		// answer) is removed too.
		_, configured := m.config[name]
		delete(m.config, name)
		m.mu.Unlock()
		if configured {
			m.namesVer.Add(1)
			return nil
		}
		return fmt.Errorf("upstream %q not found", name)
	}
	delete(m.clients, name)
	delete(m.config, name)
	m.mu.Unlock()
	m.namesVer.Add(1)

	if err := client.shutdown(); err != nil {
		log.Warn().Err(err).Str("upstream", name).Msg("error closing removed upstream")
	}

	log.Info().Str("upstream", name).Msg("upstream removed (live)")
	return nil
}

// UpstreamNames returns the names of all connected upstreams.
func (m *UpstreamManager) UpstreamNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	return names
}

// Close shuts down all upstream connections. After it returns the manager
// dials nothing more: read loops waiting out a reconnect backoff wake and end,
// and a connection a loop was in the middle of making is closed.
func (m *UpstreamManager) Close() error {
	m.closed.Store(true)
	err := m.closeClients()
	// The retry of services that did not answer ends with the manager. It is
	// waited for outside m.mu, which it takes.
	m.retryMu.Lock()
	m.retryMu.Unlock()
	m.retryWG.Wait()
	// A retry may have connected a client between the two steps.
	if err2 := m.closeClients(); err == nil {
		err = err2
	}
	return err
}

func (m *UpstreamManager) closeClients() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var firstErr error
	for name, client := range m.clients {
		if client.closed.Load() {
			continue // closed by the first pass
		}
		if err := client.shutdown(); err != nil {
			log.Error().Err(err).Str("upstream", name).Msg("close upstream")
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	for c := range m.inflight {
		_ = c.shutdown()
		delete(m.inflight, c)
	}
	return firstErr
}

// matchToolPattern matches a tool name against a pattern (supports trailing "*").
func matchToolPattern(pattern, toolName string) bool {
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(toolName, prefix)
	}
	return pattern == toolName
}

// configSnapshot is a copy of the manager's config taken under the lock.
func (m *UpstreamManager) configSnapshot() map[string]UpstreamConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyUpstreamConfigs(m.config)
}
