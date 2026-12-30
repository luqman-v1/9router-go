package proxy

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
)

const keepaliveFallbackModel = "keepalive"

const maxPendingKeepAliveLine = 256 * 1024

// syntheticKeepAliveSequenceNumber is the seed sequence for a
// keep-alive emitted before the real stream has been observed; the
// translator numbers its own first event 1, so the seed mirrors that
// convention (OmniRoute open-sse/utils/responsesSequence.ts prior art).
// With the id-stable contract such a tick is the comment frame instead
// (see responsesKeepAlive), so the seed only bounds maxSeq.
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
	maxSeq        int64
	// pending holds a line the writer has not yet seen complete, so a
	// frame split across writes is never spliced or half-read.
	pending []byte
}

func newResponsesKeepAlive(fallbackModel string) *responsesKeepAlive {
	return &responsesKeepAlive{
		fallbackModel: fallbackModel,
	}
}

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
