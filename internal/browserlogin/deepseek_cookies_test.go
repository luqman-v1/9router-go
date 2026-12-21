package browserlogin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
)

// cookieCDP answers Network.getAllCookies with a fixed cookie list.
func cookieCDP(t *testing.T, cookies string) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal(msg, &req); err != nil {
				continue
			}
			reply, _ := json.Marshal(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"cookies": json.RawMessage(cookies)},
			})
			if err := conn.WriteMessage(websocket.TextMessage, reply); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws://" + srv.URL[len("http://"):]
}

// TestReadDeepSeekCookiesDotBoundary pins the domain filter: only DeepSeek's
// own hosts (and subdomains) feed the replayed Cookie header. A bare suffix
// test also matches lookalike domains (xdeepseek.com), leaking unrelated
// sites' cookies cross-domain.
func TestReadDeepSeekCookiesDotBoundary(t *testing.T) {
	cookies := `[{"name":"site","value":"1","domain":".deepseek.com"},
	             {"name":"session","value":"2","domain":"chat.deepseek.com"},
	             {"name":"lookalike","value":"3","domain":"xdeepseek.com"},
	             {"name":"evil","value":"4","domain":"evildeepseek.com"},
	             {"name":"trailing","value":"5","domain":"deepseek.com.evil.io"},
	             {"name":"api","value":"6","domain":"api.deepseek.com"}]`
	url := cookieCDP(t, cookies)

	header, ok := readDeepSeekCookies(context.Background(), url)
	if !ok {
		t.Fatalf("cookies were not read")
	}
	want := "site=1; session=2; api=6"
	if header != want {
		t.Errorf("CookieHeader = %q, want %q", header, want)
	}
}
