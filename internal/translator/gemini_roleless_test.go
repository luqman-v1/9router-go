package translator

import "testing"

// TestNormalizeGeminiContentsForModel_RolelessContentDefaultsToUser pins the
// roleless-content fix. Prior art: maximhq/bifrost
// fb3d1c192e35eb217b4b97c2dfd5f3a5d7e02517 (#10258) — Bifrost prior art, NOT
// decolua parity. Vertex rejects a content whose role is empty, so an item that
// carries parts but no role has to become a user turn instead of being dropped.
func TestNormalizeGeminiContentsForModel_RolelessContentDefaultsToUser(t *testing.T) {
	text := func(s string) GeminiPart { return GeminiPart{Text: s} }
	user := func(parts ...GeminiPart) GeminiContent { return GeminiContent{Role: "user", Parts: parts} }
	model := func(parts ...GeminiPart) GeminiContent { return GeminiContent{Role: "model", Parts: parts} }

	tests := []struct {
		name     string
		contents []GeminiContent
		want     []GeminiContent
	}{
		{
			name: "roleless content with parts becomes a user turn and merges",
			contents: []GeminiContent{
				user(text("question")),
				{Role: "", Parts: []GeminiPart{text("subagent reply")}},
			},
			want: []GeminiContent{user(text("question"), text("subagent reply"))},
		},
		{
			name: "whitespace-only role becomes a user turn",
			contents: []GeminiContent{
				user(text("question")),
				{Role: "  \t ", Parts: []GeminiPart{text("agent_message")}},
				model(text("answer")),
			},
			want: []GeminiContent{
				user(text("question"), text("agent_message")),
				model(text("answer")),
				user(text("Continue.")),
			},
		},
		{
			name: "roleless content with only empty parts is still dropped",
			contents: []GeminiContent{
				user(text("question")),
				{Role: "", Parts: []GeminiPart{{Text: ""}}},
				{Role: "", Parts: nil},
			},
			want: []GeminiContent{user(text("question"))},
		},
		{
			name: "normal user and model sequence is untouched",
			contents: []GeminiContent{
				user(text("one")),
				model(text("two")),
				user(text("three")),
			},
			want: []GeminiContent{
				user(text("one")),
				model(text("two")),
				user(text("three")),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeGeminiContentsForModel(tt.contents, "")

			if len(got) != len(tt.want) {
				t.Fatalf("len = %d, want %d\ngot  %+v\nwant %+v", len(got), len(tt.want), got, tt.want)
			}
			for i := range got {
				if got[i].Role != tt.want[i].Role {
					t.Fatalf("turn %d role = %q, want %q", i, got[i].Role, tt.want[i].Role)
				}
				if len(got[i].Parts) != len(tt.want[i].Parts) {
					t.Fatalf("turn %d parts = %+v, want %+v", i, got[i].Parts, tt.want[i].Parts)
				}
				for j := range got[i].Parts {
					if got[i].Parts[j].Text != tt.want[i].Parts[j].Text {
						t.Errorf("turn %d part %d = %+v, want %+v", i, j, got[i].Parts[j], tt.want[i].Parts[j])
					}
				}
			}
		})
	}
}
