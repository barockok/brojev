package mcpserver

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/barockok/brojev/internal/daemon"
)

// socketCaller is the Caller of a brojev-mcp process: brojevd over its unix
// socket, started (or upgraded) on demand, with a lease that tells the daemon
// this process is alive and the key environment forwarded to it.
type socketCaller struct {
	leaseMu sync.Mutex
	leases  map[string]*daemon.LeaseConn // session base -> open lease

	// keysFP dedupes key forwarding: the daemon only needs a key it did not
	// inherit (for example a CapSolver key set after it started).
	keysMu sync.Mutex
	keysFP string
}

func (c *socketCaller) Call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	if err := daemon.Ensure(ctx); err != nil {
		return nil, err
	}
	c.holdLease(ctx, session)
	// A missing key must not break primitives; run returns the error so a
	// missing Jev key is reported where it matters.
	if err := c.forwardKeysOnce(ctx, session); err != nil && method == "run" {
		return nil, err
	}
	var out json.RawMessage
	err := daemon.CallAs(ctx, session, method, params, &out)
	return out, err
}

// forwardKeysOnce sends the key environment to the daemon when it changed
// since this process last sent it. Page tools need the keys too: the
// Turnstile fallback reads CAPSOLVER_API_KEY inside the daemon.
func (c *socketCaller) forwardKeysOnce(ctx context.Context, session string) error {
	keys := daemon.KeyEnv()
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	fp := string(b)
	c.keysMu.Lock()
	defer c.keysMu.Unlock()
	if fp == c.keysFP {
		return nil
	}
	if err := daemon.CallAs(ctx, session, "keys", keys, nil); err != nil {
		return err
	}
	c.keysFP = fp
	return nil
}

// holdLease keeps one connection open to the daemon so it knows this process
// is alive, and re-opens it after a daemon restart. Best effort: without it
// sessions are simply never cleaned up.
func (c *socketCaller) holdLease(ctx context.Context, session string) {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	if l := c.leases[session]; l != nil {
		select {
		case <-l.Done():
			delete(c.leases, session)
		default:
			return
		}
	}
	if c.leases == nil {
		c.leases = map[string]*daemon.LeaseConn{}
	}
	if l, err := daemon.Lease(ctx, session); err == nil {
		c.leases[session] = l
	}
}
