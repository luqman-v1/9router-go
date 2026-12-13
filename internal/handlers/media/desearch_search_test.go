package media

import (
	"net/url"
	"strings"
	"testing"
)

func TestDesearchSearchParams(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantURL string
		wantErr string
	}{
		{
			name:    "query only",
			body:    `{"query":"golang generics"}`,
			wantURL: "https://api.desearch.ai/web?query=golang+generics",
		},
		{
			name:    "offset mapped to start",
			body:    `{"query":"q","offset":10}`,
			wantURL: "https://api.desearch.ai/web?query=q&start=10",
		},
		{
			name:    "prompt fallback",
			body:    `{"prompt":"fallback q"}`,
			wantURL: "https://api.desearch.ai/web?query=fallback+q",
		},
		{
			name:    "negative offset refused",
			body:    `{"query":"q","offset":-1}`,
			wantErr: "between 0 and 100",
		},
		{
			name:    "offset above 100 refused",
			body:    `{"query":"q","offset":101}`,
			wantErr: "between 0 and 100",
		},
		{
			name:    "missing query refused",
			body:    `{"offset":0}`,
			wantErr: "missing query",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := desearchSearchParams("https://api.desearch.ai/web", []byte(tt.body))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("desearchSearchParams(%s) err = %v, want containing %q", tt.body, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("desearchSearchParams(%s) unexpected err: %v", tt.body, err)
			}
			u, _ := url.Parse(got)
			want, _ := url.Parse(tt.wantURL)
			if u.Query().Encode() != want.Query().Encode() {
				t.Fatalf("params = %q, want %q", u.RawQuery, want.RawQuery)
			}
		})
	}
}
