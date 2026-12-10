package mcodelease

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"time"
)

type leaseRequest struct {
	Version     int    `json:"version"`
	RequestID   string `json:"requestId"`
	Capability  string `json:"capability"`
	Method      string `json:"method"`
	MinValidity int64  `json:"minValidityMs,omitempty"`
}

type leaseResponse struct {
	OK    bool `json:"ok"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result *struct {
		Status      string `json:"status"`
		Generation  int64  `json:"generation"`
		ExpiresAtMs int64  `json:"expiresAtMs"`
		AccessToken string `json:"accessToken"`
	} `json:"result"`
}

func encodeFrame(v any) ([]byte, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, leaseError(CodeInternalError, "marshal request: %v", err)
	}
	if len(payload) == 0 || len(payload) > MaxFrameBytes {
		return nil, leaseError(CodeInvalidRequest, "Frame payload out of bounds.")
	}
	frame := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(frame[:4], uint32(len(payload)))
	copy(frame[4:], payload)
	return frame, nil
}

// sendRequest dials the broker, writes one frame and reads one frame back.
// The dial is context-aware so a request cancelled by the client does not
// wait out the timeout.

func exchangeFrame(ctx context.Context, conn net.Conn, req leaseRequest, timeout time.Duration) (*leaseResponse, error) {
	// The context governs the exchange whenever it carries a deadline: the
	// ctx.Done() branch below closes the connection, and that close is what
	// unblocks the parked write. A transport deadline set to the same instant
	// would race it — both expire together, the netpoller's coarser clock
	// usually delivers the transport timeout first, and the caller then sees
	// "i/o timeout" instead of context.DeadlineExceeded. So the transport
	// deadline is only armed when there is no context deadline to honour, as
	// the backstop for a broker that stops answering mid-exchange.
	if _, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(time.Time{})
	} else {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	frame, err := encodeFrame(req)
	if err != nil {
		return nil, err
	}
	// A blocked write on a synchronous transport (a named pipe, a net.Pipe)
	// is not interrupted by a cancelled context, so the write is moved off
	// the caller's goroutine and the caller waits on either outcome. Without
	// this, a client that disconnects mid-request keeps the goroutine parked
	// until the transport's own timeout expires.
	writeErr := make(chan error, 1)
	go func() { _, werr := conn.Write(frame); writeErr <- werr }()
	select {
	case err := <-writeErr:
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, leaseError(CodeBrokerUnavailable, "Cannot write to auth broker: %v", err)
		}
	case <-ctx.Done():
		// Closing the conn is what actually unblocks the parked write.
		_ = conn.Close()
		// The error the parked write finally reports is deliberately
		// discarded: the caller is being handed ctx.Err(), and the write's
		// own error is the consequence of that close.
		<-writeErr //nolint:errcheck // drained on purpose; the caller gets ctx.Err()
		return nil, ctx.Err()
	}
	header := make([]byte, 4)
	if err := readFullCtx(ctx, conn, header); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header)
	if n == 0 || n > MaxFrameBytes {
		return nil, leaseError(CodeProtocolMismatch, "Broker sent an invalid frame length.")
	}
	payload := make([]byte, n)
	if err := readFullCtx(ctx, conn, payload); err != nil {
		return nil, err
	}
	var resp leaseResponse
	if err := json.Unmarshal(payload, &resp); err != nil {
		return nil, leaseError(CodeProtocolMismatch, "Broker sent a non-JSON frame.")
	}
	return &resp, nil
}

// readFullCtx reads exactly len(buf) bytes, abandoning the wait when the
// context is done. A synchronous transport's Read is not interrupted by a
// cancelled context, so the read runs on its own goroutine and closing the
// conn is what releases it.
func readFullCtx(ctx context.Context, conn net.Conn, buf []byte) error {
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := io.ReadFull(conn, buf)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return leaseError(CodeBrokerUnavailable, "Broker closed the connection early: %v", r.err)
		}
		return nil
	case <-ctx.Done():
		_ = conn.Close()
		<-done
		return ctx.Err()
	}
}

func assertOK(resp *leaseResponse) (*leaseResponse, error) {
	if resp != nil && resp.OK {
		return resp, nil
	}
	if resp != nil && resp.Error != nil {
		if _, known := errorMessages[resp.Error.Code]; known {
			return nil, leaseError(resp.Error.Code, "")
		}
	}
	return nil, leaseError(CodeInternalError, "")
}

// Status asks the broker whether the desktop app is installed, running and
// signed in. It is read-only: it leases nothing.
