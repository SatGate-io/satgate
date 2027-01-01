package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
)

// Transport reads JSON-RPC messages from a stream and writes responses back.
type Transport interface {
	// ReadMessage blocks until a message is available, then returns it.
	ReadMessage(ctx context.Context) (json.RawMessage, error)

	// WriteMessage sends a JSON-RPC message.
	WriteMessage(ctx context.Context, msg json.RawMessage) error

	// Close shuts down the transport.
	Close() error
}

// upstreamMessage keeps framing evidence with the bytes it describes, without
// changing the Transport interface. Other transports do not attest completeness.
type upstreamMessage struct {
	raw      json.RawMessage
	complete bool
}

func readUpstreamMessage(ctx context.Context, t Transport) (upstreamMessage, error) {
	if reader, ok := t.(interface {
		readUpstreamMessage(context.Context) (upstreamMessage, error)
	}); ok {
		return reader.readUpstreamMessage(ctx)
	}
	raw, err := t.ReadMessage(ctx)
	return upstreamMessage{raw: raw}, err
}

const upstreamReplyLimit = 10 * 1024 * 1024

// upstreamSSEFrame observes the same tokens that ScanLines delivers. At EOF,
// ScanLines can turn a bare CR into an empty token; that is not a blank line
// terminated by LF or CRLF. Preserve delivery but do not attest such frames.
type upstreamSSEFrame struct {
	bytes       int
	terminated  bool
	nonJSONTrim bool
}

func (f *upstreamSSEFrame) split(data []byte, atEOF bool) (int, []byte, error) {
	n, token, err := bufio.ScanLines(data, atEOF)
	if token != nil {
		// Saturate for long-running streams without a delimiter.
		f.bytes = min(f.bytes+n, upstreamReplyLimit+1)
		f.terminated = n > 0 && data[n-1] == '\n'
	}
	return n, token, err
}

func (f *upstreamSSEFrame) data(line string) string {
	raw := strings.TrimPrefix(line, "data:")
	trimmed := strings.TrimSpace(raw)
	f.nonJSONTrim = f.nonJSONTrim || len(trimmed) != len(strings.Trim(raw, " 	\n\r"))
	return trimmed
}

func (f *upstreamSSEFrame) end() bool {
	complete := f.terminated && f.bytes <= upstreamReplyLimit && !f.nonJSONTrim
	*f = upstreamSSEFrame{}
	return complete
}

// --- stdio transport ---

// StdioTransport implements MCP over stdio (newline-delimited JSON).
type StdioTransport struct {
	reader  *bufio.Scanner
	writer  io.Writer
	writeMu sync.Mutex
	closer  io.Closer
}

// NewStdioTransport creates a transport over stdin/stdout (or any reader/writer pair).
func NewStdioTransport(r io.Reader, w io.Writer, closer io.Closer) *StdioTransport {
	scanner := bufio.NewScanner(r)
	// MCP messages can be large (tool results with full documents)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024) // 10MB max

	return &StdioTransport{
		reader: scanner,
		writer: w,
		closer: closer,
	}
}

func (t *StdioTransport) ReadMessage(ctx context.Context) (json.RawMessage, error) {
	// Scanner.Scan is blocking — we use a channel to respect context cancellation
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)

	go func() {
		if t.reader.Scan() {
			line := t.reader.Bytes()
			// Make a copy since scanner reuses the buffer
			cpy := make([]byte, len(line))
			copy(cpy, line)
			ch <- result{data: cpy}
		} else {
			err := t.reader.Err()
			if err == nil {
				err = io.EOF
			}
			ch <- result{err: err}
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return json.RawMessage(r.data), nil
	}
}

func (t *StdioTransport) WriteMessage(ctx context.Context, msg json.RawMessage) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	// Write message followed by newline (NDJSON). A write may have delivered
	// part of the message even when it fails, so it counts as sent unless the
	// pipe was already closed (see dispatch_record.go).
	n, err := t.writer.Write(msg)
	noteWrite(ctx, n, err)
	if err != nil {
		return err
	}
	_, err = t.writer.Write([]byte("\n"))
	return err
}

func (t *StdioTransport) Close() error {
	if t.closer != nil {
		return t.closer.Close()
	}
	return nil
}

// --- Upstream stdio transport (manages a subprocess) ---

// ProcessTransport wraps a subprocess stdin/stdout as a Transport.
type ProcessTransport struct {
	*StdioTransport
	cmd            interface{ Wait() error } // *exec.Cmd
	transportEpoch transportEpoch
}

func (t *ProcessTransport) WriteMessage(ctx context.Context, msg json.RawMessage) error {
	if err := t.transportEpoch.check(); err != nil {
		return err
	}
	return t.StdioTransport.WriteMessage(ctx, msg)
}

// NewProcessTransport creates a transport connected to a subprocess.
func NewProcessTransport(stdin io.Writer, stdout io.Reader, closer io.Closer, cmd interface{ Wait() error }) *ProcessTransport {
	return &ProcessTransport{
		StdioTransport: NewStdioTransport(stdout, stdin, closer),
		cmd:            cmd,
	}
}

func (t *ProcessTransport) Close() error {
	err := t.StdioTransport.Close()
	if t.cmd != nil {
		if waitErr := t.cmd.Wait(); waitErr != nil {
			log.Debug().Err(waitErr).Msg("upstream process exited")
			if err == nil {
				err = waitErr
			}
		}
	}
	return err
}

// --- Message routing helper ---

// ParseMessage attempts to parse raw JSON into a Request or Response.
// Returns (request, nil) for requests, (nil, response) for responses.
func ParseMessage(data json.RawMessage) (*Request, *Response, error) {
	// Quick check: does it have a "method" field? → request
	// Does it have "result" or "error"? → response
	var probe struct {
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, nil, fmt.Errorf("invalid JSON-RPC message: %w", err)
	}

	if probe.Method != "" {
		var req Request
		if err := json.Unmarshal(data, &req); err != nil {
			return nil, nil, err
		}
		return &req, nil, nil
	}

	if probe.Result != nil || probe.Error != nil {
		var resp Response
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, nil, err
		}
		return nil, &resp, nil
	}

	return nil, nil, fmt.Errorf("message is neither request nor response")
}
