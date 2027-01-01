package mcpserver

import (
	"context"
	"io"
	"net/http"
)

// SetTransportEpoch provides a lease for credential-bearing transports. It is
// set once before Start. The caller retains responsibility for closing the
// manager on expiry; the lease bars new traffic even during that close.
func (m *UpstreamManager) SetTransportEpoch(epoch context.Context, admit func() error) {
	m.transportEpoch = transportEpoch{epoch, admit}
}

// SetTransportEpochSource lets the host supply a lease for each new client.
// Configure before Start. Ending a lease closes clients that use it; a
// replacement needs its own lease and does not extend an old client's lease.
func (m *UpstreamManager) SetTransportEpochSource(source func() (context.Context, error), admit func() error) {
	m.epochSource, m.transportEpoch.admit = source, admit
}

func (m *UpstreamManager) watchClientEpoch(c *UpstreamClient) {
	if m.epochSource == nil || c.epoch.ctx == nil {
		return
	}
	go func() {
		select {
		case <-c.done():
			return
		case <-c.epoch.done():
		}
		_ = c.shutdown()
		m.mu.Lock()
		if m.clients[c.name] == c {
			delete(m.clients, c.name)
			m.namesVer.Add(1)
		}
		m.mu.Unlock()
		m.lastRetry.Store(0)
	}()
}

type transportEpoch struct {
	ctx   context.Context
	admit func() error
}

func (e transportEpoch) done() <-chan struct{} {
	if e.ctx == nil {
		return nil
	}
	return e.ctx.Done()
}

func (e transportEpoch) check() error {
	if e.admit != nil {
		if err := e.admit(); err != nil {
			return err
		}
	}
	if e.ctx != nil {
		return e.ctx.Err()
	}
	return nil
}

type leasedBody struct {
	io.ReadCloser
	release func()
}

func (b leasedBody) Close() error { defer b.release(); return b.ReadCloser.Close() }

func (e transportEpoch) do(client *http.Client, req *http.Request, hasHeaders, redact bool) (*http.Response, error) {
	if err := e.check(); err != nil {
		return nil, err
	}
	if e.ctx == nil {
		return doUpstreamRedacted(client, req, hasHeaders, redact)
	}
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(e.ctx, cancel)
	release := func() { stop(); cancel() }
	if err := e.check(); err != nil {
		release()
		return nil, err
	}
	resp, err := doUpstreamRedacted(client, req.WithContext(ctx), hasHeaders, redact)
	if err != nil || resp == nil || resp.Body == nil {
		release()
		return resp, err
	}
	resp.Body = leasedBody{resp.Body, release}
	return resp, nil
}
