package proxy

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/log"
)

// Bounded continuation after a genuine upstream `finish_reason: "length"`
// (issue #2713, OmniRoute open-sse/services/streamLengthContinuation.ts).
//
// Scope: single-choice Chat Completions SSE that already delivered text. When
// the upstream ends such a turn with `length`, the terminal frames are held
// back and ONE extra request goes to the same executor and connection,
// prefilled with the delivered text. The client still gets a single terminal
// and a single `[DONE]`, and usage that adds up both runs.
//
// Bounds: one extra request, a cap on its output tokens, a wall-clock deadline
// measured from the moment the terminal is held, and a cap on the bytes held.
// A limit the client set itself is never extended. Whenever the extension
// cannot be proven safe (it fails, stalls, uses tools, or does not echo the
// end of the delivered text) the original frames are delivered unchanged, so
// the failure mode is exactly the feature-off behaviour.

const (
	// LengthContinuationMaxExtraTokens caps the extension's output tokens.
	LengthContinuationMaxExtraTokens = 2048
	// LengthContinuationTimeout bounds the whole extension, measured from the
	// moment the terminal was held.
	LengthContinuationTimeout = 30 * time.Second
	// LengthContinuationMaxHeldBytes caps the bytes held back and the bytes
	// drained from the extension.
	LengthContinuationMaxHeldBytes = 64 * 1024
	// minContinuationOverlapChars is the smallest echoed seam a continuation
	// must show before it is accepted as a resume rather than a suspected
	// restart (OmniRoute MIN_CONTINUATION_OVERLAP_CHARS).
	minContinuationOverlapChars = 8
	// maxUnterminatedEventChars stops parsing an event with no boundary.
	maxUnterminatedEventChars = 1024 * 1024
)

// ReopenWithBody opens a fresh upstream body for a rewritten request.
type ReopenWithBody func(ctx context.Context, body []byte) (io.ReadCloser, error)

// LengthContinuationEligible reports static request eligibility (Chat
// Completions, one choice, no audio, no linked session) and the smallest
// output limit the client itself put on the request, or -1 when it set none.
func LengthContinuationEligible(body []byte) (clientLimit int, ok bool) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return -1, false
	}
	messages, ok := req["messages"].([]any)
	if !ok || len(messages) == 0 {
		return -1, false
	}
	if n, present := req["n"]; present && n != nil {
		if f, isNum := n.(float64); !isNum || f != 1 {
			return -1, false
		}
	}
	if audio, present := req["audio"]; present && audio != nil {
		return -1, false
	}
	for _, key := range []string{"previous_response_id", "conversation", "session_id", "thread_id"} {
		if v, present := req[key]; present && v != nil && v != "" {
			return -1, false
		}
	}
	limit := -1
	for _, key := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		if f, isNum := req[key].(float64); isNum && f > 0 && int(f) > 0 {
			if limit == -1 || int(f) < limit {
				limit = int(f)
			}
		}
	}
	return limit, true
}

type lcMode int

const (
	lcScan lcMode = iota
	lcHeld
	lcPass
)

// lcFold carries the scan state over the relayed events.
type lcFold struct {
	text         string
	tool         bool
	refusal      bool
	multiChoice  bool
	finishReason string
	usage        map[string]any
}

// LengthContinuationStream relays the upstream SSE, folds the delivered text,
// holds a `length` terminal, and settles it with one bounded continuation
// request. Everything before the terminal passes through untouched; on any
// failure the held frames go out verbatim.
type LengthContinuationStream struct {
	src         io.ReadCloser
	reopen      ReopenWithBody
	baseCtx     context.Context
	body        []byte
	clientLimit int

	out       []byte
	scratch   []byte
	pending   []byte
	mode      lcMode
	held      [][]byte
	heldBytes int
	fold      lcFold
	sawDone   bool
	settled   bool
	eof       bool
	finalErr  error
}

// NewLengthContinuationStream wraps an upstream chat SSE body.
func NewLengthContinuationStream(ctx context.Context, upstream io.ReadCloser, reopen ReopenWithBody, body []byte, clientLimit int) *LengthContinuationStream {
	return &LengthContinuationStream{
		src:         upstream,
		reopen:      reopen,
		baseCtx:     ctx,
		body:        body,
		clientLimit: clientLimit,
		scratch:     make([]byte, 4096),
	}
}

// Read relays the (possibly extended) stream.
func (s *LengthContinuationStream) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.eof {
			return 0, s.finalErr
		}
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// fill reads one chunk, splits complete events, and consumes them.
func (s *LengthContinuationStream) fill() error {
	n, err := s.src.Read(s.scratch)
	if n > 0 {
		s.pending = append(s.pending, s.scratch[:n]...)
		s.drainPending()
	}
	if err == nil {
		if s.mode == lcHeld && s.sawDone && !s.settled {
			s.settle()
			s.eof = true
			s.finalErr = io.EOF
		}
		return nil
	}
	s.finish(err)
	return nil
}

// drainPending splits complete events off the pending tail and consumes them.
func (s *LengthContinuationStream) drainPending() {
	for {
		end, ok := nextEventBoundary(s.pending)
		if !ok {
			break
		}
		event := s.pending[:end]
		s.pending = s.pending[end:]
		s.out = append(s.out, s.consume(event)...)
	}
	if s.mode == lcScan && len(s.pending) > maxUnterminatedEventChars {
		s.mode = lcPass
	}
	if s.mode == lcPass && len(s.pending) > 0 {
		s.out = append(s.out, s.pending...)
		s.pending = nil
	}
	if s.mode == lcHeld && s.heldBytes+len(s.pending) > LengthContinuationMaxHeldBytes {
		s.out = append(s.out, s.abandon()...)
		s.out = append(s.out, s.pending...)
		s.pending = nil
	}
}

// finish ends the relay: flush the unfinished tail, settling a held terminal.
func (s *LengthContinuationStream) finish(err error) {
	tail := s.pending
	s.pending = nil
	switch s.mode {
	case lcHeld:
		if s.heldBytes+len(tail) > LengthContinuationMaxHeldBytes {
			s.out = append(s.out, s.abandon()...)
			s.out = append(s.out, tail...)
		} else {
			if len(tail) > 0 {
				s.held = append(s.held, append([]byte(nil), tail...))
				s.heldBytes += len(tail)
			}
			if !s.settled {
				s.settle()
			} else {
				s.out = append(s.out, s.heldVerbatim()...)
			}
		}
	default:
		s.out = append(s.out, tail...)
	}
	s.eof = true
	s.finalErr = err
}

// consume folds one complete event and returns the bytes to relay now.
func (s *LengthContinuationStream) consume(raw []byte) []byte {
	if s.mode == lcPass {
		return raw
	}
	done, frame := parseSSEEvent(raw)
	if s.mode == lcHeld {
		s.held = append(s.held, append([]byte(nil), raw...))
		s.heldBytes += len(raw)
		if done {
			s.sawDone = true
		}
		if frame != nil {
			if usage, ok := frame["usage"].(map[string]any); ok {
				s.fold.usage = usage
			}
		}
		if s.heldBytes <= LengthContinuationMaxHeldBytes {
			return nil
		}
		return s.abandon()
	}
	// Scan mode.
	s.foldEvent(frame)
	reason := s.firstFinishReason(frame)
	if reason == "length" && s.mayContinue() {
		s.mode = lcHeld
		s.held = [][]byte{append([]byte(nil), raw...)}
		s.heldBytes = len(raw)
		if s.heldBytes > LengthContinuationMaxHeldBytes {
			return s.abandon()
		}
		return nil
	}
	if reason != "" {
		s.mode = lcPass
	}
	return raw
}

// abandon releases the held frames unchanged and passes everything after.
func (s *LengthContinuationStream) abandon() []byte {
	s.mode = lcPass
	log.Info("stream", "length continuation: held-byte cap reached, releasing frames unchanged")
	out := s.heldVerbatim()
	s.held = nil
	s.heldBytes = 0
	return out
}

func (s *LengthContinuationStream) heldVerbatim() []byte {
	out := make([]byte, 0, s.heldBytes)
	for _, h := range s.held {
		out = append(out, h...)
	}
	return out
}

// mayContinue reports whether the turn so far is continuable: text was
// delivered, no tool call, no refusal, single choice.
func (s *LengthContinuationStream) mayContinue() bool {
	return len(s.fold.text) > 0 && !s.fold.tool && !s.fold.refusal && !s.fold.multiChoice
}

func (s *LengthContinuationStream) foldEvent(frame map[string]any) {
	if frame == nil {
		return
	}
	if usage, ok := frame["usage"].(map[string]any); ok {
		s.fold.usage = usage
	}
	choices, ok := frame["choices"].([]any)
	if !ok {
		return
	}
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if idx, isNum := choice["index"].(float64); isNum && idx != 0 {
			s.fold.multiChoice = true
			continue
		}
		if delta, ok := choice["delta"].(map[string]any); ok {
			if content, isStr := delta["content"].(string); isStr {
				s.fold.text += content
			}
			if tc, ok := delta["tool_calls"].([]any); ok && len(tc) > 0 {
				s.fold.tool = true
			}
			if delta["function_call"] != nil {
				s.fold.tool = true
			}
			if refusal, isStr := delta["refusal"].(string); isStr && len(refusal) > 0 {
				s.fold.refusal = true
			}
		}
		if reason, isStr := choice["finish_reason"].(string); isStr {
			s.fold.finishReason = reason
		}
	}
}

// firstFinishReason reads the literal finish_reason of the event's first
// choice; the relay only holds on choice 0.
func (s *LengthContinuationStream) firstFinishReason(frame map[string]any) string {
	if frame == nil {
		return ""
	}
	choices, ok := frame["choices"].([]any)
	if !ok || len(choices) == 0 {
		return ""
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return ""
	}
	reason, _ := choice["finish_reason"].(string)
	return reason
}

// settle decides, runs the one extension, and buffers what the client still
// has to receive: the replacement frames on success, the held frames verbatim
// on every failure.
func (s *LengthContinuationStream) settle() {
	s.settled = true
	held := s.heldVerbatim()
	extraCap := s.resolveExtraTokenCap()
	if extraCap <= 0 {
		log.Info("stream", "length continuation: skipped, client limit spent")
		s.out = append(s.out, held...)
		return
	}
	contBody := buildContinuationBody(s.body, s.fold.text, extraCap)
	if contBody == nil {
		log.Info("stream", "length continuation: skipped, request not continuable")
		s.out = append(s.out, held...)
		return
	}
	log.Info("stream", "length continuation: extending length stop", "cap", extraCap)
	extCtx, cancel := context.WithTimeout(s.baseCtx, LengthContinuationTimeout)
	defer cancel()
	ext, err := s.reopen(extCtx, contBody)
	if err != nil || ext == nil {
		log.Info("stream", "length continuation: extension request failed", "error", err)
		s.out = append(s.out, held...)
		return
	}
	raw, done, fail := drainExtension(ext, LengthContinuationMaxHeldBytes)
	_ = ext.Close()
	if fail != "" {
		log.Info("stream", "length continuation: extension unusable", "reason", fail)
		s.out = append(s.out, held...)
		return
	}
	extFold, _ := foldExtension(raw)
	suffix, overlap := trimContinuationOverlap(s.fold.text, extFold.text)
	switch {
	case extFold.multiChoice || extFold.tool || extFold.refusal:
		fail = "unsafe-content"
	case len(extFold.text) == 0:
		fail = "empty"
	case extFold.finishReason == "":
		fail = "no-terminal"
	case extFold.finishReason == "tool_calls" || extFold.finishReason == "function_call":
		fail = "unsafe-content"
	case overlap < minContinuationOverlapChars:
		fail = "uncertain-seam"
	case len(strings.TrimSpace(suffix)) == 0:
		fail = "no-suffix"
	}
	if fail != "" {
		log.Info("stream", "length continuation: extension rejected", "reason", fail)
		s.out = append(s.out, held...)
		return
	}
	var lengthFrame map[string]any
	if _, f := parseSSEEvent(s.held[0]); f != nil {
		lengthFrame = f
	}
	log.Info("stream", "length continuation: extended", "suffixChars", len(suffix))
	s.out = append(s.out, buildSuccessFrames(lengthFrame, suffix, extFold.finishReason, s.fold.usage, extFold.usage, s.sawDone || done)...)
}

// resolveExtraTokenCap returns the extra output tokens the extension may use,
// or 0 when the client's own limit is spent or unknown.
func (s *LengthContinuationStream) resolveExtraTokenCap() int {
	if s.clientLimit < 0 {
		return LengthContinuationMaxExtraTokens
	}
	used, ok := s.fold.usage["completion_tokens"].(float64)
	if !ok {
		return 0
	}
	remaining := s.clientLimit - int(used)
	if remaining <= 0 {
		return 0
	}
	return min(LengthContinuationMaxExtraTokens, remaining)
}

// buildContinuationBody prefills the delivered text as an assistant turn and
// bounds the extension's output. A limit key the request already carries is
// overwritten (never extended beyond the cap).
func buildContinuationBody(body []byte, delivered string, extraCap int) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	messages, ok := m["messages"].([]any)
	if !ok || len(messages) == 0 {
		return nil
	}
	if delivered != "" {
		messages = append(messages, map[string]any{"role": "assistant", "content": delivered})
		m["messages"] = messages
	}
	m["stream"] = true
	if _, ok := m["max_completion_tokens"]; ok {
		m["max_completion_tokens"] = extraCap
	} else {
		m["max_tokens"] = extraCap
	}
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return out
}

// drainExtension reads the extension fully and bounded; it stops at [DONE],
// EOF, a read error, or the byte cap.
func drainExtension(ext io.Reader, maxBytes int) (raw []byte, done bool, fail string) {
	buf := make([]byte, 4096)
	for {
		n, err := ext.Read(buf)
		if n > 0 {
			raw = append(raw, buf[:n]...)
			if bytes.Contains(raw, []byte("data: [DONE]")) || bytes.Contains(raw, []byte("data:[DONE]")) {
				return raw, true, ""
			}
			if len(raw) > maxBytes {
				return raw, false, "overflow"
			}
		}
		if err != nil {
			if err == io.EOF {
				return raw, false, ""
			}
			return raw, false, "stream-error"
		}
	}
}

// foldExtension folds the drained extension over its complete events only: an
// event cut before its blank line was never a delivered event.
func foldExtension(raw []byte) (lcFold, bool) {
	var fold lcFold
	done := false
	rest := raw
	for {
		end, ok := nextEventBoundary(rest)
		if !ok {
			break
		}
		event := rest[:end]
		rest = rest[end:]
		eventDone, frame := parseSSEEvent(event)
		if eventDone {
			done = true
		}
		if frame != nil {
			if usage, ok := frame["usage"].(map[string]any); ok {
				fold.usage = usage
			}
			foldLCEvent(&fold, frame)
		}
	}
	return fold, done
}

func foldLCEvent(fold *lcFold, frame map[string]any) {
	choices, ok := frame["choices"].([]any)
	if !ok {
		return
	}
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if idx, isNum := choice["index"].(float64); isNum && idx != 0 {
			fold.multiChoice = true
			continue
		}
		if delta, ok := choice["delta"].(map[string]any); ok {
			if content, isStr := delta["content"].(string); isStr {
				fold.text += content
			}
			if tc, ok := delta["tool_calls"].([]any); ok && len(tc) > 0 {
				fold.tool = true
			}
			if delta["function_call"] != nil {
				fold.tool = true
			}
			if refusal, isStr := delta["refusal"].(string); isStr && len(refusal) > 0 {
				fold.refusal = true
			}
		}
		if reason, isStr := choice["finish_reason"].(string); isStr {
			fold.finishReason = reason
		}
	}
}

// trimContinuationOverlap strips the longest leading run of continuation that
// duplicates a trailing run of emitted (a model re-emitting its last tokens),
// bounded to a 512-rune seam. It returns the suffix and the overlap length.
func trimContinuationOverlap(emitted, continuation string) (suffix string, overlap int) {
	if continuation == "" {
		return "", 0
	}
	if emitted == "" {
		return continuation, 0
	}
	e, c := []rune(emitted), []rune(continuation)
	maxK := min(min(len(e), len(c)), 512)
	for k := maxK; k > 0; k-- {
		if string(e[len(e)-k:]) == string(c[:k]) {
			return string(c[k:]), k
		}
	}
	return continuation, 0
}

// nextEventBoundary returns the end offset of the next complete SSE event
// (separator included), honouring both LF and CRLF framing.
func nextEventBoundary(b []byte) (int, bool) {
	lnn := bytes.Index(b, []byte("\n\n"))
	crcrlf := bytes.Index(b, []byte("\r\n\r\n"))
	switch {
	case lnn >= 0 && (crcrlf < 0 || lnn < crcrlf):
		return lnn + 2, true
	case crcrlf >= 0:
		return crcrlf + 4, true
	default:
		return 0, false
	}
}

// parseSSEEvent extracts the joined data payload of one event: [DONE] sets
// done; anything else parses as JSON when it can.
func parseSSEEvent(raw []byte) (done bool, frame map[string]any) {
	var data bytes.Buffer
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		trimmed := bytes.TrimLeft(line, " \t")
		if bytes.HasPrefix(trimmed, []byte("data:")) {
			data.Write(bytes.TrimSpace(trimmed[len("data:"):]))
			data.WriteByte('\n')
		}
	}
	payload := bytes.TrimSpace(data.Bytes())
	if len(payload) == 0 {
		return false, nil
	}
	if bytes.Equal(payload, []byte("[DONE]")) {
		return true, nil
	}
	var f map[string]any
	if err := json.Unmarshal(payload, &f); err != nil || f == nil {
		return false, nil
	}
	return false, f
}

// sumUsage merges b's numeric fields onto a; nested objects merge recursively.
func sumUsage(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		current, exists := out[k]
		if !exists {
			out[k] = v
			continue
		}
		if cn, cIsNum := current.(float64); cIsNum {
			if vn, vIsNum := v.(float64); vIsNum {
				out[k] = cn + vn
				continue
			}
		}
		if cm, cIsMap := current.(map[string]any); cIsMap {
			if vm, vIsMap := v.(map[string]any); vIsMap {
				out[k] = sumUsage(cm, vm)
			}
		}
	}
	return out
}

// buildSuccessFrames renders the frames that replace the held terminal when
// the extension was accepted: the length event's own delta (if any), the
// suffix, one terminal carrying the summed usage, and [DONE] when one was due.
func buildSuccessFrames(lengthFrame map[string]any, suffix, finishReason string, baseUsage, extUsage map[string]any, sawDone bool) []byte {
	identity := map[string]any{}
	usageInline := false
	if lengthFrame != nil {
		for k, v := range lengthFrame {
			if k == "choices" || k == "usage" {
				continue
			}
			identity[k] = v
		}
		_, usageInline = lengthFrame["usage"].(map[string]any)
	}
	combined := baseUsage
	if baseUsage != nil && extUsage != nil {
		combined = sumUsage(baseUsage, extUsage)
	}
	var out bytes.Buffer
	emit := func(frame map[string]any) {
		if b, err := json.Marshal(frame, json.Deterministic(true)); err == nil {
			out.Write([]byte("data: "))
			out.Write(b)
			out.Write([]byte("\n\n"))
		}
	}
	if lengthFrame != nil {
		if choices, ok := lengthFrame["choices"].([]any); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]any); ok {
				if delta, ok := choice["delta"].(map[string]any); ok && len(delta) > 0 {
					emit(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}})
				}
			}
		}
	}
	if suffix != "" {
		emit(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": suffix}}}})
	}
	terminal := map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}}}
	for k, v := range identity {
		terminal[k] = v
	}
	if usageInline && combined != nil {
		terminal["usage"] = combined
	}
	emit(terminal)
	if !usageInline && combined != nil {
		usageFrame := map[string]any{"choices": []any{}}
		for k, v := range identity {
			usageFrame[k] = v
		}
		usageFrame["usage"] = combined
		emit(usageFrame)
	}
	if sawDone {
		out.WriteString("data: [DONE]\n\n")
	}
	return out.Bytes()
}

// Close releases the current upstream body.
func (s *LengthContinuationStream) Close() error {
	if s.src == nil {
		return nil
	}
	return s.src.Close()
}
