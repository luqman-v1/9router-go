package proxy

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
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
// real stream has been observed. With the id-stable contract such a tick is
// the comment frame instead (see responsesKeepAlive), so this is kept for the
// pre-stream seed and the translator's own first-event convention (OmniRoute
// open-sse/utils/responsesSequence.ts prior art).
const syntheticKeepAliveSequenceNumber = 1

// responsesKeepAlive rebuilds the Responses-lane keep-alive frame from the
// identity of the real stream: once a whole identity-carrying data: line
// (response.created / response.in_progress) has been written downstream, the
// keep-alive reuses that response's id, created_at, model and a
// sequence_number past the highest observed event instead of inventing a
// second response. Before any such line passes, frame() returns the comment
// heartbeat: a synthetic id would break openai-node's identity guard
// ("Lifecycle response identity changed" when response.id differs across
// lifecycle events), so a pre-identity tick keeps the socket warm without
// inventing a second response (OmniRoute 332e93b95 responsesKeepaliveFrame.ts
// prior art — not decolua parity).
//
// Not safe for concurrent use: the HeartbeatWriter mutex covers both observe
// (Write) and frame (heartbeat).
type responsesKeepAlive struct {
	// fallbackModel is the model the client requested, used when the
	// observed events do not name one (this repo's own response.created
	// omits it).
	fallbackModel string
	haveID        bool
	id            string
	createdAt     int64
	model         string
	seq           int64
	maxSeq        int64
	// pending holds a line the writer has not yet seen complete, so a
	// frame split across writes is never spliced or half-read.
	pending []byte
}

// newResponsesKeepAlive seeds the pre-stream state. No identity is invented:
// haveID stays false until a whole identity-carrying line passes, and frame()
// returns the comment heartbeat until then.
func newResponsesKeepAlive(fallbackModel string) *responsesKeepAlive {
	return &responsesKeepAlive{
		fallbackModel: fallbackModel,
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

// readIdentity adopts the identity of one complete line and tracks the
// highest sequence_number seen on any data: line. A line without the data:
// prefix, or whose JSON does not parse, is ignored: only a whole, readable
// line may rewrite the identity. Identity requires a response.created or
// response.in_progress type with a non-empty id and created_at; the model
// falls back to the requested model, then keepaliveFallbackModel (this
// repo's own response.created omits it).
func (r *responsesKeepAlive) readIdentity(line []byte) {
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	var ev struct {
		Type           string   `json:"type"`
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
	if ev.SequenceNumber != nil && int64(*ev.SequenceNumber) > r.maxSeq {
		r.maxSeq = int64(*ev.SequenceNumber)
	}
	if ev.Type != "response.created" && ev.Type != "response.in_progress" {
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
	r.haveID = true
}

// frame renders the keep-alive. Before the real identity exists it is the
// comment heartbeat (see responsesKeepAlive); after, a complete
// response.in_progress event reusing the real identity with a
// sequence_number past the highest observed event, so gap-detecting clients
// never see a duplicate. The response object carries the full field set a
// strict decoder validates (id, created_at, model, status, output).
func (r *responsesKeepAlive) frame() []byte {
	if !r.haveID {
		return DefaultHeartbeatFrame
	}
	payload := struct {
		Type           string `json:"type"`
		SequenceNumber int64  `json:"sequence_number"`
		Response       struct {
			ID                string `json:"id"`
			Object            string `json:"object"`
			CreatedAt         int64  `json:"created_at"`
			Status            string `json:"status"`
			Model             string `json:"model"`
			Output            []any  `json:"output"`
			Error             any    `json:"error"`
			IncompleteDetails any    `json:"incomplete_details"`
			Background        bool   `json:"background"`
			ParallelToolCalls bool   `json:"parallel_tool_calls"`
			ToolChoice        string `json:"tool_choice"`
			Tools             []any  `json:"tools"`
		} `json:"response"`
	}{
		Type:           "response.in_progress",
		SequenceNumber: r.maxSeq + 1,
	}
	payload.Response.ID = r.id
	payload.Response.Object = "response"
	payload.Response.CreatedAt = r.createdAt
	payload.Response.Status = "in_progress"
	payload.Response.Model = r.model
	payload.Response.Output = []any{}
	payload.Response.IncompleteDetails = nil
	payload.Response.Error = nil
	payload.Response.Background = false
	payload.Response.ParallelToolCalls = true
	payload.Response.ToolChoice = "auto"
	payload.Response.Tools = []any{}
	frame, err := json.Marshal(payload)
	if err != nil {
		return DefaultHeartbeatFrame
	}
	return fmt.Appendf(nil, "event: response.in_progress\ndata: %s\n\n", frame)
}
