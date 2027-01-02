package proxy

import (
	"bytes"
	stdjson "encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Frames appended when an upstream OpenAI SSE stream ends without the
// terminal frame a strict client requires.
const (
	// sseDoneFrame closes every stream.
	sseDoneFrame = "data: [DONE]\n\n"
	// sseStopTerminal completes a turn the upstream deliberately ended
	// ([DONE] received) but never closed with finish_reason. DONE is an
	// intentional end, so the turn completed: "stop".
	sseStopTerminal = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	// sseToolCallsTerminal is sseStopTerminal for a turn that streamed
	// tool-call deltas: a client that dispatches tools off finish_reason
	// must see "tool_calls", not "stop".
	sseToolCallsTerminal = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"
	// sseTruncatedTerminal marks a stream that died mid-turn (EOF or read
	// error before [DONE]): the turn did not complete.
	sseTruncatedTerminal = "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"network_error\"}]}\n\n"
)

// SSETruncatedTerminal and SSEDoneFrame are the closing frames the chat
// passthrough relay synthesizes when an upstream it relays ends without them —
// the same frames sseCopier writes on the executor lanes (issue #2914).
const (
	SSETruncatedTerminal = sseTruncatedTerminal
	SSEDoneFrame         = sseDoneFrame
)

const (
	// maxSSEHoldback caps the unterminated line fragment held back between
	// reads. A real sentinel line (`data: [DONE]`) is a few dozen bytes, so
	// anything longer is mid-line content streaming through.
	maxSSEHoldback = 4096
	// sseTailSize is the rolling window used to catch a terminal token split
	// across two reads.
	sseTailSize = 64
)

// Reused event-separation bytes. writeRaw never mutates its input, so these
// can be shared instead of allocating a new slice on every split or blank fix.
var (
	sseNL   = []byte("\n")
	sseNLNL = []byte("\n\n")
)

// SSECopy reads from upstream in a raw loop and writes each chunk to the client.
// A simplified passthrough that does NOT parse SSE framing — use when translation is not needed.
// onChunk is called for each chunk before writing (for metrics/TTFT tracking).
// Optional patchers rewrite a `data:` payload needing repair before it reaches
// the client (e.g. the reasoning-alias lift); a patched payload is re-serialized
// in place of the original line. Returns the first upstream or write error so a
// truncated stream is not reported as a successful completion.
//
// The stream is kept OpenAI-compliant for strict clients (Oh My Pi):
//   - a bare `data: [DONE]` arriving without a prior terminal frame gains a
//     `finish_reason: "stop"` frame first, otherwise the client fails with
//     "stream closed before a finish_reason was received";
//   - EOF or a read error before [DONE] gains an in-band error frame.
//
// A provider-injected error event (OpenRouter relaying a dead downstream as
// `choices: []` plus `error: {...}` on HTTP 200) is swallowed instead of
// relayed and fails the turn: without this the stream reads as a served
// success, usage is logged as success, and the sick connection is never
// locked out of rotation. Detection is inline per line — no holdback, so the
// first content byte still reaches the client as fast as before.
func SSECopy(w http.ResponseWriter, upstream io.Reader, flusher http.Flusher, onChunk func([]byte), patchers ...func([]byte) []byte) error {
	return SSECopyFormat(w, upstream, flusher, SSEFormatOpenAI, onChunk, patchers...)
}

// SSECopyFormat is SSECopy for a lane whose terminal frame is not OpenAI-shaped:
// the native Gemini lane needs the bare Google RPC error envelope.
func SSECopyFormat(w http.ResponseWriter, upstream io.Reader, flusher http.Flusher, format SSEClientFormat, onChunk func([]byte), patchers ...func([]byte) []byte) error {
	// Allocate a local buffer instead of using the shared pool. The buffer is
	// alive for the entire read loop, so there is no safe point to return it
	// to the pool, and the pool would add a race window between ReleaseByteSlice
	// and the next iteration's write/flush completing.
	buf := make([]byte, 4096)
	c := &sseCopier{w: w, flusher: flusher, trailingNL: 2, toolFill: NewStreamToolCallIDFill(), patchers: patchers, format: format}
	for {
		n, err := upstream.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if onChunk != nil {
				onChunk(chunk)
			}
			if bytes.Contains(chunk, []byte("data:")) {
				c.seenSSE = true
			}
			if ferr := c.feed(chunk); ferr != nil {
				return fmt.Errorf("write stream to client: %w", ferr)
			}
			if c.hasDone {
				return c.inbandFailure()
			}
		}
		if err != nil {
			if err == io.EOF {
				if ferr := c.finish(); ferr != nil {
					return ferr
				}
				return nil
			}
			// HTTP 200 is already on the wire, so the abort cannot be
			// reported as a status code. Close it in-band instead: an
			// error frame the client can parse, never a fabricated
			// successful finish_reason (upstream 93001213).
			c.abort(err)
			return fmt.Errorf("read upstream stream: %w", err)
		}
	}
}

type sseCopier struct {
	w           http.ResponseWriter
	flusher     http.Flusher
	pending     []byte // unterminated trailing line fragment
	spilledLine bool   // prefix was already forwarded; remainder is not a new line
	scratch     []byte // pending-join reuse: consumed synchronously in feed
	winScratch  []byte // terminal-scan window reuse: consumed synchronously in observe
	tail        [sseTailSize]byte
	tailLen     int
	trailingNL  int // trailing '\n' count of everything written, capped at 2
	hasTerminal bool
	hasDone     bool
	seenSSE     bool
	// sawToolCall records a relayed delta carrying a non-empty tool_calls
	// array, so the injected terminal can report "tool_calls".
	sawToolCall bool
	// toolFill mints ids for tool-call fragments that open a new index
	// without one; nil when the relay carries no chat chunks worth patching.
	toolFill *StreamToolCallIDFill
	// patchers rewrite a complete data line's payload before it is relayed
	// (e.g. the reasoning-alias lift); nil slices relay verbatim.
	patchers []func([]byte) []byte
	// lastLineData reports whether the most recent relayed line was a `data:`
	// line with no blank line since. Some providers pack two chunks
	// back-to-back with a single '\n' between them, which per SSE is one event
	// whose payload is both lines joined — a strict client then fails to
	// JSON-parse two objects. A `data:` line following another one therefore
	// gains a blank separator (upstream ocg tool-call streams, 2026-11-26).
	lastLineData bool
	// lastDataValid reports whether the payload of that last `data:` line is
	// a complete JSON value on its own. The split only happens when both the
	// previous and the current payload are independently valid, so a provider
	// that splits one JSON object across several `data:` lines keeps its
	// single event.
	lastDataValid bool
	// eventHasMetadata prevents changing named events or their ID association.
	eventHasMetadata bool
	// seenInbandError tracks a provider-injected error event swallowed from
	// the relay. inbandCode/Msg hold the first one seen; the turn fails only
	// when no completion preceded it (inbandFailure).
	seenInbandError bool
	inbandCode      int
	inbandMsg       string
	// relayedOutput marks that client-visible content was already relayed,
	// which makes a later billing-quota frame post-output: the turn is
	// committed and final (issue #1774).
	relayedOutput bool
	// preOutputQuota records a first-frame structured billing-quota error:
	// the frame is swallowed with no gateway error frame standing in for it,
	// and the reported failure is the reversible one the combo rotates on.
	preOutputQuota     bool
	preOutputQuotaCode string
	// committedQuota records a billing-quota frame that arrived after output
	// was relayed: the committed stream keeps the error frame and the chain
	// stops, because a committed turn is never retried on another account.
	committedQuota bool
	// format is the client wire format for a terminal frame this copier
	// synthesizes; the Gemini lane needs the bare Google RPC envelope.
	format SSEClientFormat
}

func (c *sseCopier) feed(chunk []byte) error {
	c.observe(chunk)
	data := chunk
	if len(c.pending) > 0 {
		// The join is consumed synchronously inside this call, so one
		// reusable buffer serves every read instead of a fresh alloc each.
		c.scratch = append(c.scratch[:0], c.pending...)
		c.scratch = append(c.scratch, chunk...)
		c.pending = c.pending[:0]
		data = c.scratch
	}
	if idx := bytes.LastIndexByte(data, '\n'); idx >= 0 {
		if err := c.writeEvents(data[:idx+1]); err != nil {
			return err
		}
		if c.hasDone {
			return nil
		}
		return c.hold(data[idx+1:])
	}
	return c.hold(data)
}

func (c *sseCopier) hold(frag []byte) error {
	if len(frag) == 0 {
		return nil
	}
	if len(frag) > maxSSEHoldback {
		if err := c.writeRaw(frag[:len(frag)-maxSSEHoldback]); err != nil {
			return err
		}
		frag = frag[len(frag)-maxSSEHoldback:]
		c.spilledLine = true
		c.lastDataValid = false
	}
	c.pending = append(c.pending, frag...)
	return nil
}

// writeEvents forwards lines that all end with '\n'. The first real [DONE]
// sentinel line ends the stream: when no terminal frame preceded it, a
// `finish_reason: "stop"` frame is injected first. Bytes after the sentinel
// are dropped — nothing valid follows [DONE].
//
// Two `data:` lines that arrive with only a single '\n' between them are split
// by a blank line. OpenAI chat streams carry one JSON payload per event; a
// strict client (Kilo / AI SDK, OpenAI SDK) joins the two `data:` lines into a
// single event payload separated by '\n' and fails with `JSON Parse error`
// when the provider packs a tool-call chunk and its terminal chunk
// back-to-back. A provider that already emits the blank line is untouched.
//
// The split is restricted to independently complete JSON payloads: two
// adjacent `data:` lines are separated only when both carry a complete JSON
// value on their own. A provider that legitimately splits one JSON object
// across several `data:` lines of the same event is therefore preserved — the
// first line is not complete JSON, so no separator is inserted and the client
// still receives one event. Named events are not modified. Lines streamed out
// before their full payload can be checked (over maxSSEHoldback) are not
// repaired; bounding memory and preserving streaming takes priority. Validity
// is checked only on `data:` lines; plain content chunks that skip the
// tool-call patcher are the only extra scan.
//
// Provider-injected error lines are swallowed, not relayed, so a dead
// upstream never completes as a served success.
func (c *sseCopier) writeEvents(complete []byte) error {
	start, segStart := 0, 0
	for start < len(complete) {
		eol := bytes.IndexByte(complete[start:], '\n') + start
		line := complete[start : eol+1]
		if c.spilledLine {
			c.spilledLine = false
			start = eol + 1
			continue
		}
		if ssePayloadIsDone(line) {
			if err := c.writeRaw(complete[segStart:start]); err != nil {
				return err
			}
			return c.writeDoneLine()
		}
		if c.swallowInbandError(line) {
			if err := c.writeRaw(complete[segStart:start]); err != nil {
				return err
			}
			segStart = eol + 1
			// The swallowed line is not relayed, so the boundary state of
			// the last emitted line is unchanged.
			start = eol + 1
			continue
		}
		// The same predicate the peeker commits on: a line carrying
		// client-visible content means the turn is no longer reversible.
		if HasSSEContent(line) {
			c.relayedOutput = true
		}
		if patched, ok := c.patchLine(line); ok {
			if err := c.writeRaw(complete[segStart:start]); err != nil {
				return err
			}
			patchedValid := sseDataPayloadValid(patched)
			// patchLine only rebuilds a `data:` line, so a separator is
			// needed exactly when both payloads are independently valid.
			if c.lastLineData && c.lastDataValid && !c.eventHasMetadata && patchedValid {
				if err := c.writeRaw(sseNL); err != nil {
					return err
				}
			}
			if err := c.writeRaw(patched); err != nil {
				return err
			}
			segStart = eol + 1
			c.lastLineData = true
			c.lastDataValid = patchedValid
			start = eol + 1
			continue
		}
		isData := sseLineIsData(line)
		var curValid bool
		if isData {
			curValid = sseDataPayloadValid(line)
			// Two independently complete JSON payloads with no blank between
			// them: close the first event before the second one is written.
			// A payload that is not complete JSON (a provider splitting one
			// object across data: lines) stays joined, as SSE intends.
			if c.lastLineData && c.lastDataValid && !c.eventHasMetadata && curValid {
				if err := c.writeRaw(complete[segStart:start]); err != nil {
					return err
				}
				if err := c.writeRaw(sseNL); err != nil {
					return err
				}
				segStart = start
			}
		}
		c.trackEventBoundary(line, isData)
		if isData {
			c.lastDataValid = curValid
		}
		start = eol + 1
	}
	return c.writeRaw(complete[segStart:])
}

// trackEventBoundary records whether line left an event carrying a payload.
// Only a blank line terminates an SSE event, so `event:`, `id:`, `retry:` and
// comment lines leave the previous `data:` state in place; a following `data:`
// line therefore still belongs to the same event and is split by the caller
// under this lane's one-JSON-per-`data:`-line assumption.
func (c *sseCopier) trackEventBoundary(line []byte, isData bool) {
	if isData {
		c.lastLineData = true
		return
	}
	if sseLineIsBlank(line) {
		c.lastLineData = false
		c.eventHasMetadata = false
		return
	}
	// Named-event fields can belong to the preceding event. Do not insert a
	// separator after them, which would reassign that metadata on dispatch.
	trimmed := bytes.TrimSpace(line)
	if bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("id:")) || bytes.HasPrefix(trimmed, []byte("retry:")) {
		c.eventHasMetadata = true
		c.lastDataValid = false
	}
}

// sseLineIsData reports whether a line (including its terminator) carries a
// `data:` field.
func sseLineIsData(line []byte) bool {
	trimmed := bytes.TrimLeft(line, " \t")
	return bytes.HasPrefix(trimmed, []byte("data:"))
}

// sseLineIsBlank reports whether a line is an event-separating blank line.
func sseLineIsBlank(line []byte) bool {
	return len(bytes.Trim(line, " \t\r\n")) == 0
}

// sseDataPayloadValid reports whether a `data:` line carries a complete JSON
// value on its own. It is the guard that keeps the packed-event split from
// breaking a provider that legitimately spreads one JSON object across several
// `data:` lines of a single SSE event.
func sseDataPayloadValid(line []byte) bool {
	trimmed := bytes.TrimLeft(line, " \t")
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return false
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return false
	}
	return stdjson.Valid(payload)
}

func (c *sseCopier) patchLine(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimLeft(line, " \t")
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil, false
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return nil, false
	}
	changed := false
	for _, patch := range c.patchers {
		if next := patch(payload); !bytes.Equal(next, payload) {
			payload = next
			changed = true
		}
	}
	if c.toolFill != nil {
		if filled, ok := c.toolFill.Fill(payload); ok {
			payload = filled
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	term := []byte("\n")
	if bytes.HasSuffix(line, []byte("\r\n")) {
		term = []byte("\r\n")
	}
	out := make([]byte, 0, int64(len("data: "))+int64(len(payload))+int64(len(term)))
	out = append(out, []byte("data: ")...)
	out = append(out, payload...)
	out = append(out, term...)
	return out, true
}

// writeDoneLine closes the stream on the [DONE] sentinel. An error-only
// stream (provider error, no completion) closes with the gateway's own error
// frame instead of a fabricated successful terminal.
// Exactly one sentinel reaches the client: the frame is the canonical
// "data: [DONE]\n\n" (upstream sentinels arrive as `\r\n`, unterminated, or
// without the space) and hasDone makes finish() skip the tail (upstream
// 9ae6e147, #5592).
func (c *sseCopier) writeDoneLine() error {
	if c.seenInbandError && !c.hasTerminal {
		if c.preOutputQuota {
			// The swallowed billing-quota frame closes the stream with
			// nothing: no gateway error frame may stand in for it, or the
			// client would see the very frame that must never arrive.
			c.hasDone = true
			return &PreOutputQuotaError{Code: c.preOutputQuotaCode, Msg: c.inbandMsg}
		}
		return c.writeErrorClose()
	}
	// The sentinel must be its own SSE event. Some providers emit the terminal
	// chunk and the following `data: [DONE]` back-to-back, with no blank line
	// between them; without a separator OpenAI clients join both data lines
	// into one payload and fail with `JSONDecodeError: Extra data` instead of
	// closing the stream. ensureBlank is a no-op when the previous event is
	// already blank-line terminated (including an empty stream).
	if err := c.ensureBlank(); err != nil {
		return err
	}
	if !c.hasTerminal {
		terminal := sseStopTerminal
		if c.sawToolCall {
			terminal = sseToolCallsTerminal
		}
		if err := c.writeRaw([]byte(terminal)); err != nil {
			return err
		}
		c.hasTerminal = true
	}
	if err := c.writeRaw([]byte(sseDoneFrame)); err != nil {
		return err
	}
	c.hasDone = true
	return nil
}

// swallowInbandError reports whether line is a provider-injected error event
// that must not reach the client, recording the first one seen. An error
// arriving after a terminal frame is left alone: the turn already completed,
// so the answer stands (mirrors the codex stream rule that an upstream error
// beside real output is not a failure).
func (c *sseCopier) swallowInbandError(line []byte) bool {
	if c.hasTerminal {
		return false
	}
	if isEventErrorLine(line) {
		return true
	}
	code, msg, ok := DetectInbandSSEError(line)
	if !ok {
		return false
	}
	// A structured billing-quota frame splits on reversibility: before any
	// output it is credential-scoped and the stream was never committed, so
	// the account can be swapped; after output the turn is final and the
	// chain must stop instead of retrying a committed stream (issue #1774).
	if quota := InbandBillingQuotaCode(line); quota != "" {
		if c.relayedOutput {
			c.committedQuota = true
		} else {
			c.preOutputQuota = true
			c.preOutputQuotaCode = quota
		}
	}
	if !c.seenInbandError {
		c.seenInbandError = true
		c.inbandCode, c.inbandMsg = code, msg
	}
	return true
}

func (c *sseCopier) inbandFailure() error {
	if c.seenInbandError && !c.hasTerminal {
		return UpstreamFailure(c.inbandCode, c.inbandMsg)
	}
	return nil
}

// writeErrorClose ends an error-only turn with the gateway's own error frame
// (which already carries the closing [DONE]) instead of a fabricated
// successful finish_reason. OpenAI clients raise on a `data:` payload
// carrying `error` rather than keeping truncated text (upstream 93001213).
func (c *sseCopier) writeErrorClose() error {
	if err := c.ensureBlank(); err != nil {
		return err
	}
	if err := c.writeRaw(BuildStreamErrorBytes(c.inbandCode, c.inbandMsg, c.format)); err != nil {
		return err
	}
	// Build the failure before marking the stream closed: inbandFailure only
	// fires while no completion was recorded, and the flags below would
	// disarm it.
	failure := UpstreamFailure(c.inbandCode, c.inbandMsg)
	if c.committedQuota {
		// Committed output plus a billing-quota frame is a final turn:
		// the frame above was relayed, so report the in-band stop and the
		// chain does not retry the committed stream on the next account.
		failure = &inbandFinishError{msg: c.inbandMsg}
	}
	c.hasTerminal = true
	c.hasDone = true
	return failure
}

// finish flushes any held fragment and closes an unterminated SSE stream the
// same way the old EOF path did (PR #4079): blank-line separation, then
// `finish_reason: "network_error"` unless a terminal frame was seen, then
// [DONE]. A held `data: [DONE]` without trailing newline is a deliberate end
// and gains the "stop" terminal instead — but only when no sentinel has
// already been written, so a stream carrying [DONE] never gains a second one
// (upstream 9ae6e147, #5592).
//
// An error-only stream (provider error, no completion) closes with the
// gateway's error frame and reports the failure, so the turn is locked out
// of rotation instead of being logged as a served success.
func (c *sseCopier) finish() error {
	if c.hasDone {
		return nil
	}
	if len(c.pending) > 0 {
		frag := c.pending
		c.pending = nil
		if c.spilledLine {
			c.spilledLine = false
			if err := c.writeRaw(frag); err != nil {
				return err
			}
		} else if ssePayloadIsDone(frag) {
			return c.writeDoneLine()
		} else {
			if c.lastLineData && c.lastDataValid && !c.eventHasMetadata && sseDataPayloadValid(frag) {
				if err := c.writeRaw(sseNL); err != nil {
					return err
				}
			}
			if !c.swallowInbandError(frag) {
				if err := c.writeRaw(frag); err != nil {
					return err
				}
			}
		}
	}
	if c.seenSSE {
		if c.seenInbandError && !c.hasTerminal {
			if c.preOutputQuota {
				// Nothing was relayed and the swallowed frame must not be
				// replaced by the gateway's own: close empty and report the
				// reversible failure the combo rotates on (issue #1774).
				c.hasDone = true
				return &PreOutputQuotaError{Code: c.preOutputQuotaCode, Msg: c.inbandMsg}
			}
			return c.writeErrorClose()
		}
		if err := c.ensureBlank(); err != nil {
			return err
		}
		if !c.hasTerminal {
			if err := c.writeRaw([]byte(sseTruncatedTerminal)); err != nil {
				return err
			}
		}
		if err := c.writeRaw([]byte(sseDoneFrame)); err != nil {
			return err
		}
		c.hasDone = true
	}
	return c.inbandFailure()
}

// abort closes a stream that died after HTTP 200 with an in-band error frame
// instead of a terminal finish_reason. A fabricated "stop" or "network_error"
// finish_reason is worse than nothing: OpenAI clients treat both as a normal
// completion and keep the truncated text, so a stall timeout and a dropped
// socket are indistinguishable from a finished answer. The error frame is
// what makes the difference visible (upstream decolua/9router 93001213).
func (c *sseCopier) abort(cause error) {
	if len(c.pending) > 0 {
		frag := c.pending
		c.pending = nil
		_ = c.writeRaw(frag)
	}
	if !c.seenSSE || c.hasDone {
		return
	}
	code, message := ClassifyStreamAbort(cause)
	_ = c.ensureBlank()
	// The copier's own client format: OpenAI for every OpenAI lane, the bare
	// Google RPC envelope for the native Gemini lane. The Claude-named path
	// terminates in the executor that already owns that translation, and sends
	// its own event: error frame.
	_ = c.writeRaw(BuildStreamErrorBytes(code, message, c.format))
	c.hasTerminal = true
	c.hasDone = true
}

func (c *sseCopier) observe(chunk []byte) {
	if !c.sawToolCall && sseCarriesToolCall(chunk) {
		c.sawToolCall = true
	}
	if !c.hasTerminal {
		if sseHasTerminalToken(chunk) {
			c.hasTerminal = true
		} else if c.tailLen > 0 {
			head := chunk
			if len(head) > 32 {
				head = head[:32]
			}
			// Same synchronous window as the pending-join: reused buffer,
			// scanned before the next read touches it.
			c.winScratch = append(c.winScratch[:0], c.tail[:c.tailLen]...)
			c.winScratch = append(c.winScratch, head...)
			if sseHasTerminalToken(c.winScratch) {
				c.hasTerminal = true
			}
		}
	}
	if len(chunk) >= len(c.tail) {
		copy(c.tail[:], chunk[len(chunk)-len(c.tail):])
		c.tailLen = len(c.tail)
		return
	}
	if total := c.tailLen + len(chunk); total > len(c.tail) {
		drop := total - len(c.tail)
		if drop >= c.tailLen {
			copy(c.tail[:], chunk[drop-c.tailLen:])
		} else {
			copy(c.tail[:], c.tail[drop:c.tailLen])
			copy(c.tail[c.tailLen-drop:], chunk)
		}
		c.tailLen = len(c.tail)
		return
	}
	copy(c.tail[c.tailLen:], chunk)
	c.tailLen += len(chunk)
}

func (c *sseCopier) writeRaw(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if c.w.Header().Get("Content-Type") == "" {
		c.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if _, err := c.w.Write(p); err != nil {
		return err
	}
	if c.flusher != nil {
		c.flusher.Flush()
	}
	c.noteWritten(p)
	return nil
}

func (c *sseCopier) ensureBlank() error {
	switch c.trailingNL {
	case 0:
		return c.writeRaw(sseNLNL)
	case 1:
		return c.writeRaw(sseNL)
	default:
		return nil
	}
}

func (c *sseCopier) noteWritten(p []byte) {
	trail := 0
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] != '\n' {
			break
		}
		trail++
		if trail == 2 {
			break
		}
	}
	if trail == len(p) {
		c.trailingNL += trail
		if c.trailingNL > 2 {
			c.trailingNL = 2
		}
		return
	}
	c.trailingNL = trail
}
