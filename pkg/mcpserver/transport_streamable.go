package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// StreamableHTTPTransport implements MCP over the Streamable HTTP protocol (2025-03-26 spec).
//
// Protocol:
//   - Single endpoint: all communication via HTTP POST to one URL
//   - Request: POST with Content-Type: application/json
//   - Response: either application/json (single response) or text/event-stream (streaming)
//   - Session: server may provide Mcp-Session-Id in response headers; client echoes it back
//   - Notifications: GET to same endpoint opens SSE stream for server-initiated messages
//   - Termination: DELETE to same endpoint closes the session
type StreamableHTTPTransport struct {
	transportEpoch transportEpoch
	url            string
	headers        map[string]string
	httpClient     *http.Client

	// Session management
	sessionID string
	sessionMu sync.RWMutex

	// Inbound messages (from SSE responses and notification stream)
	inbox  chan upstreamMessage
	errors chan error

	// Notification SSE stream
	notifCtx    context.Context
	notifCancel context.CancelFunc
	notifWg     sync.WaitGroup

	// Lifecycle
	ctx    context.Context
	cancel context.CancelFunc
	closed bool
	mu     sync.Mutex

	// redact keeps upstream-supplied text out of errors and logs.
	redact bool
}

// SetRedactUpstreamText makes the transport leave upstream-supplied text (a
// response body, a session id, event data, a redirect origin) out of the
// errors it returns and the logs it writes. Call it before Connect. Off by
// default.
func (t *StreamableHTTPTransport) SetRedactUpstreamText(on bool) { t.redact = on }

// NewStreamableHTTPTransport creates a transport for the MCP Streamable HTTP protocol.
// allowPrivate bypasses SSRF protection (for local dev/testing).
func NewStreamableHTTPTransport(url string, headers map[string]string, tlsSkipVerify bool, allowPrivate ...bool) *StreamableHTTPTransport {
	ctx, cancel := context.WithCancel(context.Background())
	notifCtx, notifCancel := context.WithCancel(ctx)

	ap := len(allowPrivate) > 0 && allowPrivate[0]
	httpClient := newUpstreamHTTPClient(tlsSkipVerify, ap)

	return &StreamableHTTPTransport{
		url:         strings.TrimRight(url, "/"),
		headers:     headers,
		httpClient:  httpClient,
		inbox:       make(chan upstreamMessage, 64),
		errors:      make(chan error, 8),
		ctx:         ctx,
		cancel:      cancel,
		notifCtx:    notifCtx,
		notifCancel: notifCancel,
	}
}

// Connect validates the transport URL and optionally starts the notification listener.
// For Streamable HTTP, the actual MCP session is established with the first request
// (initialize), not during connect.
func (t *StreamableHTTPTransport) Connect(ctx context.Context) error {
	// Validate the URL is well-formed — don't probe the server with GET here
	// because the notification stream (SSE) would block. The notification listener
	// is started lazily after the first successful POST that returns a session ID.
	_, err := http.NewRequest("GET", t.url, nil)
	if err != nil {
		if t.redact {
			return fmt.Errorf("streamable HTTP: invalid URL")
		}
		return fmt.Errorf("streamable HTTP: invalid URL %q: %w", t.url, err)
	}

	log.Debug().Str("address", addressDigest8(t.url)).Msg("streamable HTTP transport: ready")
	return nil
}

// maybeStartNotificationListener starts the notification SSE stream after we
// have a valid session ID. Called once after the first successful POST.
func (t *StreamableHTTPTransport) maybeStartNotificationListener() {
	t.notifWg.Add(1)
	go func() {
		defer t.notifWg.Done()

		// Small delay to let the initialize handshake complete
		select {
		case <-time.After(100 * time.Millisecond):
		case <-t.notifCtx.Done():
			return
		}

		// Try a GET — if server supports it, keep streaming
		req, err := http.NewRequestWithContext(t.notifCtx, "GET", t.url, nil)
		if err != nil {
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		for k, v := range t.headers {
			req.Header.Set(k, v)
		}
		t.sessionMu.RLock()
		if t.sessionID != "" {
			req.Header.Set("Mcp-Session-Id", t.sessionID)
		}
		t.sessionMu.RUnlock()

		resp, err := t.do(req)
		if err != nil {
			if t.redact {
				log.Debug().Msg("streamable HTTP: notification stream not available")
			} else {
				log.Debug().Err(err).Msg("streamable HTTP: notification stream not available")
			}
			return
		}

		if resp.StatusCode != http.StatusOK ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			log.Debug().Int("status", resp.StatusCode).Msg("streamable HTTP: server doesn't support notification stream")
			return
		}

		defer resp.Body.Close()
		t.readSSEStream(resp.Body)
	}()
}

// (notification listener is started lazily via maybeStartNotificationListener)

// ReadMessage blocks until a message arrives from either a POST response or the notification stream.
func (t *StreamableHTTPTransport) ReadMessage(ctx context.Context) (json.RawMessage, error) {
	msg, err := t.readUpstreamMessage(ctx)
	return msg.raw, err
}

func (t *StreamableHTTPTransport) readUpstreamMessage(ctx context.Context) (upstreamMessage, error) {
	select {
	case msg := <-t.inbox:
		return msg, nil
	case <-ctx.Done():
		return upstreamMessage{}, ctx.Err()
	case <-t.ctx.Done():
		return upstreamMessage{}, fmt.Errorf("streamable HTTP transport closed")
	}
}

// WriteMessage sends a JSON-RPC message via HTTP POST and processes the response.
// The response may be a single JSON object or an SSE stream of multiple messages.
func (t *StreamableHTTPTransport) WriteMessage(ctx context.Context, msg json.RawMessage) error {
	req, err := http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(msg))
	if err != nil {
		if t.redact {
			return fmt.Errorf("streamable HTTP POST create: request could not be built")
		}
		return fmt.Errorf("streamable HTTP POST create: %w", err)
	}
	req = markNoReplay(req, msg)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	t.sessionMu.RLock()
	if t.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", t.sessionID)
	}
	t.sessionMu.RUnlock()

	resp, err := t.do(traceDispatch(ctx, req))
	if err != nil {
		return wrapUpstreamErrorRedacted("streamable HTTP POST", t.url, err, t.redact)
	}

	// Capture session ID from response and start notification listener once
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.sessionMu.Lock()
		isNew := t.sessionID == ""
		t.sessionID = sid
		t.sessionMu.Unlock()
		if isNew {
			if t.redact {
				log.Debug().Msg("streamable HTTP: session established")
			} else {
				log.Debug().Str("sessionId", sid).Msg("streamable HTTP: session established")
			}
			t.maybeStartNotificationListener()
		}
	}

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if t.redact {
			return newUpstreamStatusError(resp.StatusCode, "streamable HTTP POST %s: status %d", displayOriginOf(t.url), resp.StatusCode)
		}
		return newUpstreamStatusError(resp.StatusCode, "streamable HTTP POST %s: status %d: %s", t.url, resp.StatusCode, string(body))
	}

	ct := resp.Header.Get("Content-Type")

	switch {
	case resp.StatusCode == http.StatusNoContent || resp.ContentLength == 0:
		// Notification accepted, no response body (e.g., notifications/initialized)
		resp.Body.Close()
		return nil

	case strings.HasPrefix(ct, "text/event-stream"):
		// Streaming response — read SSE events in background
		go func() {
			defer resp.Body.Close()
			if err := t.readSSEStream(resp.Body); err != nil && t.ctx.Err() == nil {
				if t.redact {
					log.Debug().Msg("streamable HTTP: SSE response stream ended")
				} else {
					log.Debug().Err(err).Msg("streamable HTTP: SSE response stream ended")
				}
			}
		}()
		return nil

	case strings.HasPrefix(ct, "application/json"):
		// Single JSON response
		defer resp.Body.Close()
		body, complete, err := readUpstreamJSONBody(resp.Body, resp.ContentLength)
		if err != nil {
			if t.redact {
				// A chunked-body or framing error quotes upstream bytes.
				return fmt.Errorf("streamable HTTP: read response body: the body could not be read")
			}
			return fmt.Errorf("streamable HTTP: read response body: %w", err)
		}

		// Check if it's a JSON-RPC batch (array)
		trimmed := bytes.TrimSpace(body)
		// Keep the historical trim for delivery, but it can accept whitespace
		// that is not valid JSON. Such a body cannot attest a result.
		complete = complete && len(trimmed) == len(bytes.Trim(body, " 	\n\r"))
		if len(trimmed) > 0 && trimmed[0] == '[' {
			var batch []json.RawMessage
			if err := json.Unmarshal(trimmed, &batch); err != nil {
				// Not a valid batch — deliver as-is
				t.deliverMessage(upstreamMessage{raw: trimmed})
				return nil
			}
			for _, item := range batch {
				t.deliverMessage(upstreamMessage{raw: item})
			}
			return nil
		}

		t.deliverMessage(upstreamMessage{raw: trimmed, complete: complete})
		return nil

	default:
		// Unknown content type — try to read as JSON
		defer resp.Body.Close()
		body, complete, _ := readUpstreamJSONBody(resp.Body, resp.ContentLength)
		if len(body) > 0 {
			t.deliverMessage(upstreamMessage{raw: body, complete: complete})
		}
		return nil
	}
}

func readUpstreamJSONBody(r io.Reader, contentLength int64) (body []byte, complete bool, err error) {
	body, err = io.ReadAll(io.LimitReader(r, upstreamReplyLimit))
	// At the cap, the limited read cannot distinguish EOF from a paused
	// or larger reply. Use framing evidence without waiting for another byte.
	return body, err == nil && (len(body) < upstreamReplyLimit || contentLength == upstreamReplyLimit), err
}

// readSSEStream parses an SSE stream body and delivers messages to the inbox.
func (t *StreamableHTTPTransport) readSSEStream(body io.Reader) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), upstreamReplyLimit)
	var frame upstreamSSEFrame
	scanner.Split(frame.split)

	var eventType string
	var dataLines []string

	for scanner.Scan() {
		if t.ctx.Err() != nil {
			return t.ctx.Err()
		}

		line := scanner.Text()

		if line == "" {
			// End of event
			complete := frame.end()
			if len(dataLines) > 0 {
				data := strings.Join(dataLines, "\n")
				t.handleStreamEvent(eventType, data, complete)
				eventType = ""
				dataLines = nil
			}
			continue
		}

		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, frame.data(line))
		} else if strings.HasPrefix(line, ":") {
			// Comment / keep-alive
			continue
		}
	}

	// Flush any remaining event
	if len(dataLines) > 0 {
		data := strings.Join(dataLines, "\n")
		t.handleStreamEvent(eventType, data, false)
	}

	if err := scanner.Err(); err != nil {
		if t.redact {
			return fmt.Errorf("SSE scanner: the stream could not be read")
		}
		return fmt.Errorf("SSE scanner: %w", err)
	}
	return io.EOF
}

func (t *StreamableHTTPTransport) handleStreamEvent(eventType, data string, complete bool) {
	if data == "" {
		return
	}

	switch eventType {
	case "message", "":
		t.deliverMessage(upstreamMessage{raw: json.RawMessage(data), complete: complete})
	default:
		if t.redact {
			log.Debug().Msg("streamable HTTP: unknown SSE event")
			return
		}
		log.Debug().Str("event", eventType).Str("data", data[:minInt(len(data), 200)]).
			Msg("streamable HTTP: unknown SSE event")
	}
}

func (t *StreamableHTTPTransport) deliverMessage(msg upstreamMessage) {
	select {
	case t.inbox <- msg:
	default:
		log.Warn().Msg("streamable HTTP: inbox full, dropping message")
	}
}

// Close shuts down the Streamable HTTP transport and terminates the server session.
func (t *StreamableHTTPTransport) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()
	if t.transportEpoch.ctx != nil {
		defer t.httpClient.CloseIdleConnections()
	}

	// Stop notification listener
	t.notifCancel()
	t.notifWg.Wait()

	// Send DELETE to terminate server session
	t.sessionMu.RLock()
	sid := t.sessionID
	t.sessionMu.RUnlock()

	if sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		req, err := http.NewRequestWithContext(ctx, "DELETE", t.url, nil)
		if err == nil {
			req.Header.Set("Mcp-Session-Id", sid)
			for k, v := range t.headers {
				req.Header.Set(k, v)
			}
			resp, err := t.do(req)
			if err != nil {
				if t.redact {
					log.Debug().Msg("streamable HTTP: session DELETE failed")
				} else {
					log.Debug().Err(err).Msg("streamable HTTP: session DELETE failed")
				}
			} else {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
				resp.Body.Close()
				log.Debug().Int("status", resp.StatusCode).Msg("streamable HTTP: session terminated")
			}
		}
	}

	t.cancel()
	return nil
}

func (t *StreamableHTTPTransport) do(req *http.Request) (*http.Response, error) {
	return t.transportEpoch.do(t.httpClient, req, t.hasStoredHeaders(), t.redact)
}

func (t *StreamableHTTPTransport) hasStoredHeaders() bool {
	if len(t.headers) > 0 {
		return true
	}
	t.sessionMu.RLock()
	sid := t.sessionID
	t.sessionMu.RUnlock()
	return sid != ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
