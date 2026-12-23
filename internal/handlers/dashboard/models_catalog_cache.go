// Server-side cache for a connection's live /models catalogue.
//
// The dashboard's import preview asks the same question on every open, and the
// answer is a provider catalogue that changes on the order of hours: a 460-model
// cline fetch took ~2.6 s to answer, and reopening the panel paid it again. Two
// mechanisms here:
//
//   - A short TTL cache per connection, so a reopen (or a second tab) answers
//     from memory instead of the upstream. Entries are bounded and expiring, so
//     the map cannot grow without limit on the small box this gateway serves
//     from.
//   - singleflight, so fetches that arrive while a cache miss is in flight wait
//     for that one upstream call instead of each opening their own. "Import free
//     only" pressed right after "Import" is the case this collapses.
//
// Only successful responses are cached. The cached body is the provider's own
// catalogue; adding a row to the active list does not change what the upstream
// /models returns, so an import never invalidates it. Model sync does, because
// its whole purpose is to re-read the catalogue.
package dashboard

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// modelsCatalogTTL is deliberately short. It exists to absorb a reopen, a
// double-click and the free-only press right after a plain import; it is not
// meant to make a stale catalogue look current. An operator who adds a model
// upstream and reopens the panel expects to see it within the minute.
const modelsCatalogTTL = 60 * time.Second

const modelsCatalogMaxEntries = 64

type modelsCatalogEntry struct {
	body      []byte
	expiresAt time.Time
}

type modelsCatalog struct {
	mu      sync.Mutex
	entries map[string]modelsCatalogEntry
	gens    map[string]uint64
	flight  singleflight.Group
}

var liveModelsCatalog = &modelsCatalog{
	entries: make(map[string]modelsCatalogEntry),
	gens:    make(map[string]uint64),
}

func (c *modelsCatalog) serve(
	w http.ResponseWriter,
	r *http.Request,
	connID string,
	produce func(http.ResponseWriter, *http.Request),
) {
	c.mu.Lock()
	if entry, ok := c.entries[connID]; ok && time.Now().Before(entry.expiresAt) {
		c.mu.Unlock()
		writeModelsBody(w, entry.body, true)
		return
	}
	c.mu.Unlock()

	value, err, _ := c.flight.Do(connID, func() (any, error) {
		// Re-check inside the flight: a caller that queued behind a completing
		// fetch gets its body from the cache rather than a second upstream call.
		c.mu.Lock()
		if entry, ok := c.entries[connID]; ok && time.Now().Before(entry.expiresAt) {
			c.mu.Unlock()
			return entry.body, nil
		}
		// The generation this fetch answers for. If invalidate() lands while
		// produce is running, the body is already stale and must not be cached.
		gen := c.generationLocked(connID)
		c.mu.Unlock()

		capture := &captureWriter{header: make(http.Header)}
		produce(capture, r)
		if capture.status != http.StatusOK {
			return nil, modelsHTTPError{code: capture.status, body: capture.body.Bytes()}
		}
		body := capture.body.Bytes()
		c.storeIfCurrent(connID, gen, body)
		return body, nil
	})

	if err != nil {
		var he modelsHTTPError
		if errors.As(err, &he) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(he.code)
			_, _ = w.Write(he.body)
			return
		}
		http.Error(w, "failed to fetch models", http.StatusBadGateway)
		return
	}
	body, _ := value.([]byte)
	writeModelsBody(w, body, false)
}

type modelsHTTPError struct {
	code int
	body []byte
}

func (e modelsHTTPError) Error() string { return http.StatusText(e.code) }

func writeModelsBody(w http.ResponseWriter, body []byte, hit bool) {
	w.Header().Set("Content-Type", "application/json")
	if hit {
		w.Header().Set("X-Models-Cache", "hit")
	} else {
		w.Header().Set("X-Models-Cache", "miss")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (c *modelsCatalog) generationLocked(connID string) uint64 {
	if c.gens == nil {
		c.gens = make(map[string]uint64)
	}
	return c.gens[connID]
}

func (c *modelsCatalog) bumpGenerationLocked(connID string) {
	if c.gens == nil {
		c.gens = make(map[string]uint64)
	}
	c.gens[connID]++
}

func (c *modelsCatalog) store(connID string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.storeLocked(connID, body)
}

func (c *modelsCatalog) storeIfCurrent(connID string, gen uint64, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generationLocked(connID) != gen {
		return
	}
	c.storeLocked(connID, body)
}

func (c *modelsCatalog) storeLocked(connID string, body []byte) {
	now := time.Now()
	if len(c.entries) >= modelsCatalogMaxEntries {
		for key, entry := range c.entries {
			if now.After(entry.expiresAt) {
				delete(c.entries, key)
			}
		}
		if len(c.entries) >= modelsCatalogMaxEntries {
			oldestKey, oldest := "", now.Add(24*time.Hour)
			for key, entry := range c.entries {
				if entry.expiresAt.Before(oldest) {
					oldestKey, oldest = key, entry.expiresAt
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[connID] = modelsCatalogEntry{body: body, expiresAt: now.Add(modelsCatalogTTL)}
}

func (c *modelsCatalog) invalidate(connID string) {
	c.mu.Lock()
	delete(c.entries, connID)
	c.bumpGenerationLocked(connID)
	c.mu.Unlock()
	c.flight.Forget(connID)
}

type captureWriter struct {
	header      http.Header
	body        byteSlice
	status      int
	wroteHeader bool
}

type byteSlice struct {
	b []byte
}

func (s *byteSlice) Write(p []byte) (int, error) {
	s.b = append(s.b, p...)
	return len(p), nil
}

func (s *byteSlice) Bytes() []byte { return s.b }

func (cw *captureWriter) Header() http.Header { return cw.header }

func (cw *captureWriter) WriteHeader(code int) {
	if cw.wroteHeader {
		return
	}
	cw.status = code
	cw.wroteHeader = true
}

func (cw *captureWriter) Write(p []byte) (int, error) {
	if !cw.wroteHeader {
		cw.WriteHeader(http.StatusOK)
	}
	return cw.body.Write(p)
}
