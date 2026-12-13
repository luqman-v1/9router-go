package translator

import (
	"errors"
	"testing"
)

// allowedToolsBody is the common declaration set the allowed_tools cases filter.
const allowedToolsBody = `[
	{"type":"function","name":"get_weather","parameters":{"type":"object"}},
	{"type":"function","name":"delete_db","parameters":{"type":"object"}},
	{"type":"custom","name":"exec","description":"Run shell"},
	{"type":"namespace","name":"mcp__node_repl","tools":[{"type":"function","name":"js","parameters":{"type":"object"}}]},
	{"type":"web_search"}
]`

func allowedToolNames(t *testing.T, body map[string]any) []string {
	t.Helper()
	raw, ok := body["tools"].([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, item := range raw {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fn, ok := tool["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

func TestResponsesToChatRequest_AllowedToolsFiltersAndMaps(t *testing.T) {
	cases := []struct {
		name       string
		toolChoice string
		wantChoice any
		wantTools  []string
		wantErr    bool
	}{
		{
			name:       "required filters and maps to required",
			toolChoice: `{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"get_weather"}]}`,
			wantChoice: "required",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "auto filters and maps to auto",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"get_weather"}]}`,
			wantChoice: "auto",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "omitted mode defaults to auto",
			toolChoice: `{"type":"allowed_tools","tools":[{"type":"function","name":"get_weather"}]}`,
			wantChoice: "auto",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "any maps to required",
			toolChoice: `{"type":"allowed_tools","mode":"any","tools":[{"type":"function","name":"get_weather"}]}`,
			wantChoice: "required",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "none maps to none but keeps declared tools",
			toolChoice: `{"type":"allowed_tools","mode":"none","tools":[{"type":"function","name":"get_weather"}]}`,
			wantChoice: "none",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "nested allowed_tools shape works",
			toolChoice: `{"type":"allowed_tools","allowed_tools":{"mode":"required","tools":[{"type":"function","function":{"name":"get_weather"}}]}}`,
			wantChoice: "required",
			wantTools:  []string{"get_weather"},
		},
		{
			name:       "custom entry matches by name",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"custom","name":"exec"}]}`,
			wantChoice: "auto",
			wantTools:  []string{"exec"},
		},
		{
			// A hosted web_search tool is dropped by the Chat conversion (it has
			// no function), so an allowed_tools entry naming only it fails closed.
			name:       "web_search only fails closed",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"web_search_preview_2025_03_11"}]}`,
			wantErr:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantErr {
				_, err := ResponsesToChatRequest([]byte(`{"input":"hi","tools":` + allowedToolsBody + `,"tool_choice":` + tc.toolChoice + `}`))
				if !errors.Is(err, ErrInvalidToolChoice) {
					t.Fatalf("err = %v, want ErrInvalidToolChoice", err)
				}
				return
			}
			body := convertedBody(t, `{"input":"hi","tools":`+allowedToolsBody+`,"tool_choice":`+tc.toolChoice+`}`)
			if got := body["tool_choice"]; got != tc.wantChoice {
				t.Errorf("tool_choice = %v, want %v", got, tc.wantChoice)
			}
			got := allowedToolNames(t, body)
			if len(got) != len(tc.wantTools) {
				t.Fatalf("tools = %v, want %v", got, tc.wantTools)
			}
			for i := range got {
				if got[i] != tc.wantTools[i] {
					t.Errorf("tools = %v, want %v", got, tc.wantTools)
				}
			}
		})
	}
}

func TestResponsesToChatRequest_AllowedToolsFailsClosed(t *testing.T) {
	cases := []struct {
		name       string
		toolChoice string
	}{
		{
			name:       "empty tools list blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"required","tools":[]}`,
		},
		{
			name:       "undeclared tool blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"missing_tool"}]}`,
		},
		{
			// A hosted tool entry (no function) cannot match a flattened function.
			name:       "hosted tool entry blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"required","tools":[{"type":"web_search"}]}`,
		},
		{
			name:       "unknown mode blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"bogus","tools":[{"type":"function","name":"get_weather"}]}`,
		},
		{
			name:       "unknown web_search typo blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"web_search_preview_typo"}]}`,
		},
		{
			// Blocker regression: a namespace-type entry must not admit every
			// declared function. Namespace children are flattened without their
			// namespace, so the attribution is unverifiable and is denied.
			name:       "namespace entry blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"namespace","name":"mcp__node_repl"}]}`,
		},
		{
			// Same denial when the namespace is carried in the namespace field.
			name:       "namespace field entry blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"namespace","namespace":"mcp__node_repl"}]}`,
		},
		{
			// A function entry carrying a namespace qualifier claims ownership
			// that flattening cannot verify, so it is denied (fail closed).
			name:       "namespaced function entry blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"js","namespace":"mcp__node_repl"}]}`,
		},
		{
			// Same denial for the namespace_name spelling.
			name:       "namespace_name function entry blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"js","namespace_name":"mcp__node_repl"}]}`,
		},
		{
			// Presence, not a non-empty value: an empty qualifier is still an
			// ownership claim this gateway cannot verify.
			name:       "empty namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"js","namespace":""}]}`,
		},
		{
			// A whitespace-only qualifier is likewise unverifiable.
			name:       "blank namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"js","namespace":"   "}]}`,
		},
		{
			// A non-string qualifier is malformed, not absent.
			name:       "non-string namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"js","namespace":123}]}`,
		},
		{
			// A qualifier nested in the function object is the same claim.
			name:       "nested function namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","function":{"name":"js","namespace":"mcp__node_repl"}}]}`,
		},
		{
			// ...including an empty one.
			name:       "nested function empty namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","function":{"name":"js","namespace":""}}]}`,
		},
		{
			// A qualifier nested in a custom object is the same claim.
			name:       "nested custom namespace qualifier blocks all",
			toolChoice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"custom","custom":{"name":"exec","namespace_name":"mcp__node_repl"}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResponsesToChatRequest([]byte(`{"input":"hi","tools":` + allowedToolsBody + `,"tool_choice":` + tc.toolChoice + `}`))
			if !errors.Is(err, ErrInvalidToolChoice) {
				t.Fatalf("err = %v, want ErrInvalidToolChoice", err)
			}
		})
	}
}

func TestResponsesToChatRequest_AllowedToolsAbsentUnchanged(t *testing.T) {
	// No tool_choice: every declared tool survives and no choice is invented.
	body := convertedBody(t, `{"input":"hi","tools":`+allowedToolsBody+`}`)
	if got := body["tool_choice"]; got != nil {
		t.Errorf("tool_choice = %v, want absent", got)
	}
	if got := allowedToolNames(t, body); len(got) != 4 {
		t.Errorf("tools = %v, want all 4 declared functions", got)
	}
}

func TestResponsesToChatRequest_AllowedToolsEmptyDeclarationFailsClosed(t *testing.T) {
	// allowed_tools with no tools key at all blocks everything.
	_, err := ResponsesToChatRequest([]byte(`{"input":"hi","tools":` + allowedToolsBody + `,"tool_choice":{"type":"allowed_tools","mode":"auto"}}`))
	if !errors.Is(err, ErrInvalidToolChoice) {
		t.Fatalf("err = %v, want ErrInvalidToolChoice", err)
	}
}
