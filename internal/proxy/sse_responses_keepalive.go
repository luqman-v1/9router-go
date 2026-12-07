package proxy

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"time"
)

// keepaliveFallbackModel is the brand-neutral model name a Responses
// keep-alive carries before the gateway knows which model the client asked
// for (no requested model on the context) and the stream itself has not yet
// named one.
const keepaliveFallbackModel = "keepalive"

// maxPendingKeepAliveLine bounds the partial-line buffer of the identity
// tracker. A line that never completes is a broken stream, not worth
// unbounded memory on a 1 vCPU box.
const maxPendingKeepAliveLine = 256 * 1024

// syntheticKeepAliveSequenceNumber numbers a keep-alive emitted before the
// real stream has been observed; the translator numbers its own first event
// 1, so the pre-stream seed mirrors that convention (OmniRoute
// open-sse/utils/responsesSequence.ts prior art).
const syntheticKeepAliveSequenceNumber = 1

// responsesKeepAlive rebuilds the Responses-lane keep-alive frame from the
// identity of the real stream: once a whole identity-carrying data: line
// (response.created / response.in_progress) has been written downstream, the
// keep-alive reuses that response's id, created_at, model and
// sequence_number instead of inventing a second response. Before any such
// line passes it carries a per-stream synthetic identity, so a keep-alive
// that lands first still decodes.
//
// Not safe for concurrent use: the HeartbeatWriter mutex covers both observe
// (Write) and frame (heartbeat).
type responsesKeepAlive struct {
	// fallbackModel is the model the client requested, used when the
	// observed events do not name one (this repo's own response.created
	// omits it).
	fallbackModel string
	id            string
	createdAt     int64
	model         string
	seq           int64
	// pending holds a line the writer has not yet seen complete, so a
	// frame split across writes is never spliced or half-read.
	pending []byte
}

// newResponsesKeepAlive seeds the per-stream synthetic identity.
func newResponsesKeepAlive(fallbackModel string) *responsesKeepAlive {
	now := time.Now()
	return &responsesKeepAlive{
		fallbackModel: fallbackModel,
		id:            fmt.Sprintf("resp_keepalive_%d", now.UnixNano()),
		createdAt:     now.Unix(),
		model:         fallbackModel,
		seq:           syntheticKeepAliveSequenceNumber,
	}
}

// observe feeds bytes written to the client through the identity tracker.
func (r *responsesKeepAlive) observe(b []byte) {
	r.pending = append(r.pending, b...)
	for {
		i := bytes.IndexByte(r.pending, '\n')
		if i < 0 {
			break
		}
		r.readIdentity(r.pending[:i])
		r.pending = append(r.pending[:0], r.pending[i+1:]...)
	}
	if len(r.pending) > maxPendingKeepAliveLine {
		r.pending = r.pending[:0]
	}
}

// readIdentity adopts the identity of one complete line. A line without the
// data: prefix, without the event marker, or whose JSON does not parse is
// ignored: only a whole, readable line may rewrite the identity.
func (r *responsesKeepAlive) readIdentity(line []byte) {
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	if !bytes.Contains(line, []byte(`"response.created"`)) &&
		!bytes.Contains(line, []byte(`"response.in_progress"`)) {
		return
	}
	var ev struct {
		SequenceNumber *float64 `json:"sequence_number"`
		Response       struct {
			ID        string  `json:"id"`
			CreatedAt float64 `json:"created_at"`
			Model     string  `json:"model"`
		} `json:"response"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))), &ev); err != nil {
		return
	}
	if ev.Response.ID == "" || ev.Response.CreatedAt <= 0 {
		return
	}
	r.id = ev.Response.ID
	r.createdAt = int64(ev.Response.CreatedAt)
	r.model = ev.Response.Model
	if r.model == "" {
		r.model = r.fallbackModel
	}
	if r.model == "" {
		r.model = keepaliveFallbackModel
	}
	if ev.SequenceNumber != nil {
		r.seq = int64(*ev.SequenceNumber)
	}
}

// frame renders the keep-alive as a complete response.in_progress event. A
// Responses client parses SSE events only: the Vercel AI SDK
// (@ai-sdk/openai) requires response.id (string), response.created_at
// (number) and response.model (string) on every response.in_progress event
// and aborts the stream when the keep-alive arrives as a ": keep-alive"
// comment it cannot read.
func (r *responsesKeepAlive) frame() []byte {
	payload := struct {
		Type           string `json:"type"`
		SequenceNumber int64  `json:"sequence_number"`
		Response       struct {
			ID        string `json:"id"`
			Object    string `json:"object"`
			CreatedAt int64  `json:"created_at"`
			Model     string `json:"model"`
			Status    string `json:"status"`
		} `json:"response"`
	}{
		Type:           "response.in_progress",
		SequenceNumber: r.seq,
	}
	payload.Response.ID = r.id
	payload.Response.Object = "response"
	payload.Response.CreatedAt = r.createdAt
	payload.Response.Model = r.model
	payload.Response.Status = "in_progress"
	frame, err := json.Marshal(payload)
	if err != nil {
		return DefaultHeartbeatFrame
	}
	return fmt.Appendf(nil, "event: response.in_progress\ndata: %s\n\n", frame)
}
