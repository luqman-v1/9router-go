package media

import (
	"bytes"
	"net/http"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
)

// seatResponse captures one combo seat's answer so a failing seat never writes
// to the client's connection. Embedding responses are small and buffered by the
// lane anyway, so nothing streams here.
type seatResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newSeatResponse() *seatResponse {
	return &seatResponse{header: make(http.Header)}
}

func (s *seatResponse) Header() http.Header { return s.header }

func (s *seatResponse) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
}

func (s *seatResponse) Write(p []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.body.Write(p)
}

func (s *seatResponse) ok() bool {
	return s.status >= 200 && s.status < 300
}

func (s *seatResponse) commitTo(w http.ResponseWriter) {
	for name, values := range s.header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(s.body.Bytes())
}

// forwardComboEmbeddings walks a combo's seats in order and answers with the
// first one that succeeds, mirroring the fallback the chat and image lanes
// already do. Before this, a combo resolved to its first seat only: a
// rate-limited primary returned its 429 while an identical model on another
// provider sat idle.
func (h *MediaHandler) forwardComboEmbeddings(w http.ResponseWriter, r *http.Request, body []byte, combo *chat.ModelInfo) {
	var last *seatResponse
	for _, entry := range combo.ComboModels {
		seat, err := h.ChatH.ResolveModel(r.Context(), entry)
		if err != nil {
			continue
		}
		// Nested combos are not expanded here; a combo seat is expected to be a
		// concrete model, and recursing would make the walk depth unbounded.
		if len(seat.ComboModels) > 0 {
			continue
		}
		finalBody, buildURL := h.embeddingsSeatPlan(body, seat)
		attempt := newSeatResponse()
		h.forwardJSONMediaLane(attempt, r, body, finalBody, seat, "/embeddings", true, buildURL)
		if attempt.ok() {
			attempt.commitTo(w)
			return
		}
		last = attempt
	}
	if last == nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "combo has no usable embedding model")
		return
	}
	last.commitTo(w)
}
