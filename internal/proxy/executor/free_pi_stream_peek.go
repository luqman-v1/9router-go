package executor

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// free-pi's streamed ownership refusal.
//
// A stream request gets the same refusal as a plain JSON turn, but folded into
// SSE chunks: the notice arrives as ordinary `delta.content`, a final chunk
// carries `finish_reason: "stop"` with zero usage, then `[DONE]`. Relaying
// that verbatim hands the client the refusal as if it were the model's answer
// — observed in production usage history as a `success` turn whose content is
// exactly the notice. The non-streaming detector in free_pi_ownership.go
// cannot see this shape, so the streaming executor peeks before it writes a
// single byte to the client.
//
// The peek reads whole SSE events and stops at the first of:
//
//   - `[DONE]` or EOF: the verdict is taken now — a marker phrase in the
//     accumulated delta text AND no completion tokens spent (the same two
//     signals as the JSON detector).
//   - generation evidence (a tool_call delta, or reasoning text): a refusal
//     banner is plain text only, so the stream is released untouched.
//   - more than freePiStreamPeekContentBytes of accumulated content with no
//     marker phrase: the observed notice is ~124 chars and carries a marker
//     within its first words, so content that long without one cannot be
//     that notice. This is what keeps the peek's latency cost off ordinary
//     answers — roughly the first 256 bytes are held, then the stream flows.
//   - freePiStreamPeekMaxBytes buffered, or freePiStreamPeekMaxEvents events:
//     a hard bound so a marker-quoting genuine answer (which must be held
//     until its usage chunk arrives to prove tokens were spent) cannot grow
//     the buffer without limit (AGENTS.md §4.G).
//
// Releasing returns a reader that replays the buffered prefix followed by the
// unread source, so the relayed stream is byte-identical to one that was
// never peeked. A refusal verdict returns no reader: the caller discards the
// prefix wholesale and replays the request on a fresh session, exactly like
// the JSON path.
const (
	freePiStreamPeekMaxBytes      = 64 << 10
	freePiStreamPeekMaxEvents     = 256
	freePiStreamPeekContentBytes  = 256
	freePiStreamPeekRefusalStatus = http.StatusForbidden
)

// freePiPeekStreamForOwnership reads src far enough to judge whether it is a
// streamed conversation-ownership refusal. When it is not, the returned reader
// yields the unread remainder after the buffered prefix and the caller relays
// it as before. When it is, the returned reader is nil and refused is true.
//
// A read error is reported before any byte reaches the client, so the caller
// can still fail over; it is never relayed as a partial stream.
func freePiPeekStreamForOwnership(src io.Reader) (io.Reader, freePiConversationOwnershipRefusal, bool, error) {
	br := bufio.NewReaderSize(src, 4096)
	var prefix bytes.Buffer

	// A body that does not open with an SSE field is not an event stream
	// (free-pi can answer a stream request with a plain JSON document). The
	// peek only judges SSE wire shapes, so hand such a source back untouched
	// rather than consuming it line by line. The prologue moves one byte at a
	// time, so only a bounded run of leading whitespace can be consumed
	// before that verdict.
prologue:
	for {
		b, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.MultiReader(bytes.NewReader(prefix.Bytes()), br), freePiConversationOwnershipRefusal{}, false, nil
			}
			return nil, freePiConversationOwnershipRefusal{}, false, fmt.Errorf("free-pi stream peek: %w", err)
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			prefix.WriteByte(b)
			continue
		}
		if b != 'd' && b != 'e' && b != ':' {
			prefix.WriteByte(b)
			return io.MultiReader(bytes.NewReader(prefix.Bytes()), br), freePiConversationOwnershipRefusal{}, false, nil
		}
		if err := br.UnreadByte(); err != nil {
			return nil, freePiConversationOwnershipRefusal{}, false, fmt.Errorf("free-pi stream peek: %w", err)
		}
		break prologue
	}

	state := &freePiStreamPeekState{}
	var eventData []string
	events := 0
	done := false

	dispatch := func() {
		if len(eventData) == 0 {
			return
		}
		payload := strings.Join(eventData, "\n")
		eventData = eventData[:0]
		events++
		if strings.TrimSpace(payload) == "[DONE]" {
			done = true
			return
		}
		state.observe(payload)
	}

	release := func() (io.Reader, freePiConversationOwnershipRefusal, bool, error) {
		return io.MultiReader(bytes.NewReader(prefix.Bytes()), br), freePiConversationOwnershipRefusal{}, false, nil
	}

	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			prefix.WriteString(line)
			switch trimmed := strings.TrimRight(line, "\r\n"); {
			case trimmed == "":
				dispatch()
			case strings.HasPrefix(trimmed, "data:"):
				value := strings.TrimPrefix(trimmed[len("data:"):], " ")
				eventData = append(eventData, value)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return nil, freePiConversationOwnershipRefusal{}, false, fmt.Errorf("free-pi stream peek: %w", err)
			}
			if len(eventData) > 0 {
				dispatch()
			}
			if refusal, ok := state.refusal(); ok {
				return nil, refusal, true, nil
			}
			return release()
		}
		if done {
			if refusal, ok := state.refusal(); ok {
				return nil, refusal, true, nil
			}
			return release()
		}
		if state.sawGeneration ||
			(state.textLen() > freePiStreamPeekContentBytes && !state.markerSeen) ||
			prefix.Len() > freePiStreamPeekMaxBytes ||
			events > freePiStreamPeekMaxEvents {
			return release()
		}
	}
}

// freePiStreamPeekState accumulates what the peek verdict needs from the
// chunks seen so far: the visible delta text, the latest usage counter, and
// whether the stream has shown real generation (tool calls or reasoning).
type freePiStreamPeekState struct {
	text             strings.Builder
	completionTokens int
	seenUsage        bool
	sawGeneration    bool
	markerSeen       bool
}

func (s *freePiStreamPeekState) textLen() int { return s.text.Len() }

// refusal applies the same two-signal rule as freePiOwnershipRefusalInBody:
// a marker phrase in the accumulated text, and no completion tokens spent.
func (s *freePiStreamPeekState) refusal() (freePiConversationOwnershipRefusal, bool) {
	if s.sawGeneration || s.textLen() == 0 {
		return freePiConversationOwnershipRefusal{}, false
	}
	if s.seenUsage && s.completionTokens > 0 {
		// Tokens were spent producing this text, so it is a real answer.
		return freePiConversationOwnershipRefusal{}, false
	}
	if !s.markerSeen {
		return freePiConversationOwnershipRefusal{}, false
	}
	return freePiConversationOwnershipRefusal{
		status:  freePiStreamPeekRefusalStatus,
		message: freePiConversationOwnershipMessage(s.text.String()),
	}, true
}

// observe folds one SSE event payload (one chat.completion.chunk) into the
// peek state. Non-JSON payloads (error frames, keep-alives) carry no text and
// are ignored; the relay still sees them verbatim in the prefix.
func (s *freePiStreamPeekState) observe(payload string) {
	trimmed := strings.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return
	}
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          jsontext.Value `json:"content"`
				ReasoningContent jsontext.Value `json:"reasoning_content"`
				Reasoning        jsontext.Value `json:"reasoning"`
				ToolCalls        jsontext.Value `json:"tool_calls"`
			} `json:"delta"`
			Text jsontext.Value `json:"text"`
		} `json:"choices"`
		Usage *struct {
			CompletionTokens int `json:"completion_tokens"`
			// Claude Messages spells it output_tokens.
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(trimmed), &chunk, handlerutil.UpstreamBody); err != nil {
		return
	}
	if chunk.Usage != nil {
		s.seenUsage = true
		s.completionTokens = chunk.Usage.CompletionTokens + chunk.Usage.OutputTokens
	}
	for _, c := range chunk.Choices {
		if tools := strings.TrimSpace(string(c.Delta.ToolCalls)); tools != "" && tools != "null" && tools != "[]" {
			s.sawGeneration = true
		}
		if freePiDecodeContent(c.Delta.ReasoningContent) != "" || freePiDecodeContent(c.Delta.Reasoning) != "" {
			s.sawGeneration = true
		}
		s.text.WriteString(freePiDecodeContent(c.Delta.Content))
		s.text.WriteString(freePiDecodeContent(c.Text))
	}
	if !s.markerSeen && s.textLen() > 0 {
		s.markerSeen = freePiStreamTextHasMarker(s.text.String())
	}
}

// freePiStreamTextHasMarker reports whether text carries any phrase from the
// ownership-refusal family. It is the streaming counterpart of the marker
// loop in freePiOwnershipRefusalInBody, latched by the peek state so a long
// marker-quoting answer is not re-scanned per chunk.
func freePiStreamTextHasMarker(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range freePiConversationOwnershipMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
