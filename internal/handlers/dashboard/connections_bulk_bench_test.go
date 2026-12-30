package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Imports 300 synthetic provider keys into a temporary file-backed SQLite database
// with 535 existing connections. Excludes fixture setup and external validation.
func BenchmarkImportProviderConnections(b *testing.B) {
	payloads := make([]string, 300)
	for i := range payloads {
		payloads[i] = fmt.Sprintf(`{"provider":%q,"authType":"apikey","name":"New %d","apiKey":"synthetic-new-%04d","priority":1,"testStatus":"unknown"}`, "tokenharbor", i, i)
	}
	for _, sealed := range []bool{false, true} {
		for _, size := range []int{1, 100} {
			b.Run(fmt.Sprintf("vault=%t/size=%d", sealed, size), func(b *testing.B) {
				b.StopTimer()
				b.ReportAllocs()
				requests := make([]string, 0, len(payloads)/size)
				for i := 0; i < len(payloads); i += size {
					body := payloads[i]
					if size > 1 {
						body = `{"connections":[` + strings.Join(payloads[i:i+size], ",") + `]}`
					}
					requests = append(requests, body)
				}
				for range b.N {
					repo := bulkTestRepo(b, sealed)
					for i := 1; i <= 535; i++ {
						id := fmt.Sprintf("existing-%d", i)
						if err := repo.CreateProviderConnectionFull(b.Context(), id, "tokenharbor", "apikey", id, &i, fmt.Sprintf(`{"apiKey":"synthetic-existing-%04d"}`, i)); err != nil {
							b.Fatal(err)
						}
					}
					router := setupTestRouter(repo)
					b.StartTimer()
					for _, body := range requests {
						var rec *httptest.ResponseRecorder
						if size == 1 {
							rec = httptest.NewRecorder()
							req := httptest.NewRequest(http.MethodPost, "/api/connections", strings.NewReader(body))
							req.Header.Set("Content-Type", "application/json")
							router.ServeHTTP(rec, req)
						} else {
							rec = postConnectionBatch(router, body)
						}
						if rec.Code != http.StatusOK {
							b.Fatalf("status %d", rec.Code)
						}
					}
					b.StopTimer()
					var n int
					if err := repo.RawDB().QueryRow("SELECT COUNT(*) FROM providerConnections").Scan(&n); err != nil || n != 835 {
						b.Fatalf("expected 835 rows, got %d: %v", n, err)
					}
				}
			})
		}
	}
}
