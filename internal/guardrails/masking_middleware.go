package guardrails

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
)

const maskingBodyCap = maxScanBody

// Masking returns middleware that masks outbound request bodies and restores the
// response.
func Masking(store PolicyStore, audit Audit, sw Switch) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !sw.Enabled(r.Context()) {
				next.ServeHTTP(w, r)
				return
			}
			engine, err := ResolveForRequest(r.Context(), store, Target{APIKeyID: apiKeyID(r)})
			if err != nil || !engine.Enabled() {
				// Masking is on and cannot run. The request is held back rather
				// than sent as written, which is the whole rule.
				maskingUnavailable(w)
				return
			}
			masker := NewMasker(engine)
			// Close releases the final held tail. The middleware owns the
			// writer, so no caller has to remember to do it.
			serveMasked := func(next http.Handler, req *http.Request) {
				writer := restoreWriter(w, masker)
				defer writer.Close()
				next.ServeHTTP(writer, req)
			}
			if r.Body == nil || r.ContentLength == 0 {
				serveMasked(next, r)
				return
			}
			if r.ContentLength > maskingBodyCap {
				// Over the cap, exactly as the inbound tap decides: the body is
				// forwarded rather than truncated, and truncated would be a
				// corrupt request claiming to have been inspected.
				serveMasked(next, r)
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, maskingBodyCap+1))
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}
			if int64(len(body)) > maskingBodyCap {
				r.Body = joinReadCloser{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
				serveMasked(next, r)
				return
			}

			var payload any
			if terr := unmarshalBody(body, &payload); terr == nil {
				masked, out, merr := MaskJSON(payload, masker)
				if merr != nil {
					maskingUnavailable(w)
					return
				}
				masker = out
				if rendered, merr := MarshalMasked(masked); merr == nil {
					body = rendered
				}
			}

			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			serveMasked(next, r)
		})
	}
}

func restoreWriter(w http.ResponseWriter, masker *Masker) *RestoreWriter {
	return &RestoreWriter{ResponseWriter: w, masker: masker}
}

// RestoreWriter restores placeholders in a response body, streamed or not.
type RestoreWriter struct {
	http.ResponseWriter
	masker *Masker
	frame  bytes.Buffer
	closed bool
}

func (r *RestoreWriter) Write(p []byte) (int, error) {
	if r.ResponseWriter.Header().Get("Content-Type") == "" {
		r.ResponseWriter.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if r.masker == nil {
		return r.ResponseWriter.Write(p)
	}
	r.frame.Write(p)
	// A copy, not frame.Bytes(): the frame is reset and rewritten below, which
	// reuses the same backing array and would otherwise clobber what out points
	// at while it is still being read.
	out := append([]byte(nil), r.frame.Bytes()...)
	for {
		event, rest, ok := nextSSEEvent(out)
		if !ok {
			break
		}
		if _, err := r.ResponseWriter.Write([]byte(r.masker.Unmask(string(event)))); err != nil {
			return len(p), err
		}
		out = rest
	}
	// Keep the frame to the part that is not a complete event, minus a tail that
	// might be the start of a placeholder.
	r.frame.Reset()
	r.frame.Write(out)
	held := holdPartialPlaceholder(out)
	if held > 0 && held < len(out) {
		// Emit the part that cannot be part of a placeholder; hold the rest.
		if _, err := r.ResponseWriter.Write([]byte(r.masker.Unmask(string(out[:len(out)-held])))); err != nil {
			return len(p), err
		}
		r.frame.Reset()
		r.frame.Write(out[len(out)-held:])
	} else if held == 0 && len(out) > 0 {
		if _, err := r.ResponseWriter.Write([]byte(r.masker.Unmask(string(out)))); err != nil {
			return len(p), err
		}
		r.frame.Reset()
	}
	return len(p), nil
}

func (r *RestoreWriter) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *RestoreWriter) Close() {
	if r.closed {
		return
	}
	r.closed = true
	if r.masker == nil || r.frame.Len() == 0 {
		return
	}
	if r.ResponseWriter.Header().Get("Content-Type") == "" {
		r.ResponseWriter.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	_, _ = r.ResponseWriter.Write([]byte(r.masker.Unmask(r.frame.String())))
	r.frame.Reset()
}

func holdPartialPlaceholder(buf []byte) int {
	const maxPlaceholderLen = 32
	limit := len(buf)
	if limit > maxPlaceholderLen {
		limit = maxPlaceholderLen
	}
	// The OPENING PAIR marks the start, so a lone '{' — or the second brace of a
	// pair already accounted for — is not a beginning. Searching for the pair
	// rather than for '{' is what keeps a single brace from being mistaken for a
	// half-open placeholder.
	open := bytes.LastIndex(buf, []byte(PlaceholderPrefix))
	if open < 0 || open < len(buf)-limit {
		return 0
	}
	tail := buf[open:]
	if len(tail) < 2 || tail[1] != '{' {
		// A lone '{' is not the start of a placeholder.
		return 0
	}
	if bytes.Contains(tail, []byte("}}")) {
		// The placeholder finished within what arrived; nothing to hold.
		return 0
	}
	return len(tail)
}

func maskingUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":{"message":"masking is enabled but unavailable","type":"masking_unavailable","code":503}}`))
}

func unmarshalBody(body []byte, payload *any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' && trimmed[0] != '[' {
		return errNotJSONShape
	}
	if err := jsonUnmarshal(body, payload); err != nil {
		return err
	}
	return nil
}

var errNotJSONShape = &maskingShapeError{}

type maskingShapeError struct{}

func (*maskingShapeError) Error() string { return "body is not a JSON object or array" }

func jsonUnmarshal(body []byte, payload *any) error {
	return json.Unmarshal(body, payload)
}
