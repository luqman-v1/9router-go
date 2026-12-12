package chat

import (
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// alias: the repo's own alias table maps "oa" → "openai"; tests lean on it
// to prove preferences match the canonical id an alias resolves to.
func TestParseProviderPreferences(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		active  bool
		order   []string
		only    []string
		ignore  []string
		noFalls bool
		// promptCap and completionCap mirror the parsed ceiling, so a
		// max_price that arrives with an absent axis can be told apart
		// from one that capped it at zero.
		promptCap         *float64
		completionCap     *float64
		requireParameters bool
		wantRequirements  map[string]bool
		sort              string
	}{
		{
			name:   "absent object is inert",
			body:   `{"model":"x","messages":[]}`,
			active: false,
		},
		{
			name:   "malformed object is inert",
			body:   `{"provider":{"only":123}}`,
			active: false,
		},
		{
			name:   "only restricts",
			body:   `{"provider":{"only":["openai"]}}`,
			active: true,
			only:   []string{"openai"},
		},
		{
			name:   "ignore excludes",
			body:   `{"provider":{"ignore":["deepseek","groq"]}}`,
			active: true,
			ignore: []string{"deepseek", "groq"},
		},
		{
			name:   "order lists",
			body:   `{"provider":{"order":["groq","openai"]}}`,
			active: true,
			order:  []string{"groq", "openai"},
		},
		{
			name:   "sort price activates and parses",
			body:   `{"provider":{"sort":"price"}}`,
			active: true,
			sort:   "price",
		},
		{
			// The spelling is normalized: a client may capitalize the
			// metric and the gateway still knows which one it is.
			name:   "sort latency normalizes",
			body:   `{"provider":{"sort":" LATENCY "}}`,
			active: true,
			sort:   "latency",
		},
		{
			// A misspelled metric reads exactly like an absent one,
			// the same fail-open shape the max_price ceiling already
			// uses for a malformed axis: the request keeps its
			// historical path instead of failing.
			name:   "a misspelled sort value arms nothing",
			body:   `{"provider":{"sort":"throughpu"}}`,
			active: false,
		},
		{
			name:   "a sort value outside the metric set is inert",
			body:   `{"provider":{"sort":"none"}}`,
			active: false,
		},
		{
			name:    "allow_fallbacks false activates",
			body:    `{"provider":{"allow_fallbacks":false}}`,
			active:  true,
			noFalls: true,
		},
		{
			name:   "nested provider field is not the object",
			body:   `{"messages":[{"role":"user","content":"tell me about the provider"}]}`,
			active: false,
		},
		{
			name:          "max_price caps both axes",
			body:          `{"provider":{"max_price":{"prompt":1,"completion":2}}}`,
			active:        true,
			promptCap:     floatPtr(1),
			completionCap: floatPtr(2),
		},
		{
			// An axis the client did not name is nil, not zero: a zero
			// completion cap would refuse every priced model on a
			// request that only capped input.
			name:      "max_price caps only the axis sent",
			body:      `{"provider":{"max_price":{"prompt":1}}}`,
			active:    true,
			promptCap: floatPtr(1),
		},
		{
			name:   "an empty max_price object arms nothing",
			body:   `{"provider":{"max_price":{}}}`,
			active: false,
		},
		{
			name:   "a malformed max_price value leaves the steer inert",
			body:   `{"provider":{"max_price":5}}`,
			active: false,
		},
		{
			// A string axis must not arm a zero ceiling: encoding/json
			// allocates the *float64 before failing on it, so the
			// malformed value is dropped and the steer stays inert.
			name:   "a string max_price axis arms nothing",
			body:   `{"provider":{"max_price":{"prompt":"x"}}}`,
			active: false,
		},
		{
			// An axis out of float64 range is malformed the same way.
			name:   "an overflowing max_price axis arms nothing",
			body:   `{"provider":{"max_price":{"prompt":1e400}}}`,
			active: false,
		},
		{
			// A malformed axis must not drop the members written after
			// it: the ceiling is dropped and only still restricts.
			name:   "a malformed max_price axis keeps the members after it",
			body:   `{"provider":{"max_price":{"prompt":"x"},"only":["openai"]}}`,
			active: true,
			only:   []string{"openai"},
		},
		{
			name:              "require_parameters arms on its own",
			body:              `{"provider":{"require_parameters":true},"messages":[{"role":"user","content":"hi"}]}`,
			active:            true,
			requireParameters: true,
		},
		{
			// The capability set rides the steer, not the filter: a request
			// that arms the requirement and sends tools must carry tools in
			// what it filters on and in what it keys the cache with.
			name:              "require_parameters carries the detected capabilities",
			body:              `{"provider":{"require_parameters":true},"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`,
			active:            true,
			requireParameters: true,
			wantRequirements:  map[string]bool{"tools": true},
		},
		{
			// Off by default, and when off the capabilities are not read at
			// all — so an ordinary request carrying tools pays nothing.
			name: "require_parameters defaults off and reads no capabilities",
			body: `{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseProviderPreferences([]byte(tt.body))
			if got.active() != tt.active {
				t.Fatalf("active() = %v, want %v", got.active(), tt.active)
			}
			if strings.Join(got.Only, ",") != strings.Join(tt.only, ",") {
				t.Errorf("Only = %v, want %v", got.Only, tt.only)
			}
			if strings.Join(got.Ignore, ",") != strings.Join(tt.ignore, ",") {
				t.Errorf("Ignore = %v, want %v", got.Ignore, tt.ignore)
			}
			if strings.Join(got.Order, ",") != strings.Join(tt.order, ",") {
				t.Errorf("Order = %v, want %v", got.Order, tt.order)
			}
			if got.AllowFallbacks != nil && *got.AllowFallbacks == tt.noFalls {
				t.Errorf("AllowFallbacks = %v, want no-fallbacks %v", *got.AllowFallbacks, tt.noFalls)
			}
			var gotPrompt, gotCompletion *float64
			if got.MaxPrice != nil {
				gotPrompt, gotCompletion = got.MaxPrice.Prompt, got.MaxPrice.Completion
			}
			if !capMatches(gotPrompt, tt.promptCap) {
				t.Errorf("prompt cap = %v, want %v", gotPrompt, tt.promptCap)
			}
			if !capMatches(gotCompletion, tt.completionCap) {
				t.Errorf("completion cap = %v, want %v", gotCompletion, tt.completionCap)
			}
			if got.RequireParameters != tt.requireParameters {
				t.Errorf("RequireParameters = %v, want %v", got.RequireParameters, tt.requireParameters)
			}
			if len(got.Requirements) != len(tt.wantRequirements) {
				t.Fatalf("Requirements = %v, want %v", got.Requirements, tt.wantRequirements)
			}
			for k, v := range tt.wantRequirements {
				if got.Requirements[k] != v {
					t.Errorf("Requirements[%q] = %v, want %v", k, got.Requirements[k], v)
				}
			}
			if got.Sort != tt.sort {
				t.Errorf("Sort = %q, want %q", got.Sort, tt.sort)
			}
		})
	}
}

// capMatches compares one parsed ceiling axis with the expected one, with an
// absent axis compared as absent rather than as zero — the difference
// between {"max_price":{}} capping nothing and capping it at $0.
func capMatches(got, want *float64) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return *got == *want
}

// TestProviderPreferencesMaxPriceReachesTheCacheKey pins that an armed
// ceiling is a request-level routing steer in its own right, so both caches
// key it: a cached answer to an uncapped request must never be served to a
// request that capped its spend, and vice versa.
func TestProviderPreferencesMaxPriceReachesTheCacheKey(t *testing.T) {
	armed := parseProviderPreferences([]byte(`{"provider":{"max_price":{"prompt":1}}}`))
	if key := armed.canonical(); len(key) == 0 {
		t.Error("an armed max_price rendered no canonical key bytes, so both caches would share one key with an uncapped request")
	} else if !strings.Contains(string(key), "max_price") {
		t.Errorf("canonical key %s does not name the ceiling", key)
	}

	unarmed := parseProviderPreferences([]byte(`{"provider":{"max_price":{}}}`))
	if key := unarmed.canonical(); key != nil {
		t.Errorf("an unarmed max_price changed the cache key: %s", key)
	}

	inert := parseProviderPreferences([]byte(`{"model":"m"}`))
	if key := inert.canonical(); key != nil {
		t.Errorf("a request without a steer changed the cache key: %s", key)
	}
}

// TestProviderPreferencesSortReachesTheCacheKey pins that the sort
// metric is part of the steer in its own right, so both caches key it:
// two requests differing only in how they ranked the same providers can
// be served by different ones, so a cached answer to one must never
// reach the other.
func TestProviderPreferencesSortReachesTheCacheKey(t *testing.T) {
	price := parseProviderPreferences([]byte(`{"provider":{"sort":"price"}}`))
	key := price.canonical()
	if len(key) == 0 {
		t.Fatal("an armed sort rendered no canonical key bytes, so both caches would share one key with an unsorted request")
	}
	if !strings.Contains(string(key), `"sort":"price"`) {
		t.Errorf("canonical key %s does not name the metric", key)
	}

	latency := parseProviderPreferences([]byte(`{"provider":{"sort":"latency"}}`))
	if string(latency.canonical()) == string(key) {
		t.Error("a price-sorted request and a latency-sorted request shared one cache key")
	}

	// Off by default and, when off, not in the key at all: an ordinary
	// request keeps exactly its historical cache key.
	off := parseProviderPreferences([]byte(`{"provider":{"order":["groq"]}}`))
	if strings.Contains(string(off.canonical()), "sort") {
		t.Error("a steer without sort changed its cache key bytes")
	}
	inert := parseProviderPreferences([]byte(`{"provider":{"sort":"typo"}}`))
	if key := inert.canonical(); key != nil {
		t.Errorf("a misspelled sort value armed the steer: %s", key)
	}
}

// TestProviderPreferencesRequireParametersReachesTheCacheKey pins that an
// armed parameter requirement is a steer in its own right, so both caches key
// it together with the capability set it filtered on: a request that sent
// tools must not be served an answer cached for the same steer without them,
// because the two can be served by different providers.
func TestProviderPreferencesRequireParametersReachesTheCacheKey(t *testing.T) {
	withTools := parseProviderPreferences([]byte(
		`{"provider":{"require_parameters":true},"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`))
	key := withTools.canonical()
	if len(key) == 0 {
		t.Fatal("an armed require_parameters rendered no canonical key bytes")
	}
	if !strings.Contains(string(key), "require_parameters") {
		t.Errorf("canonical key %s does not name the requirement", key)
	}
	if !strings.Contains(string(key), "requirements") {
		t.Errorf("canonical key %s does not carry the detected capabilities", key)
	}
	if !strings.Contains(string(key), "tools") {
		t.Errorf("canonical key %s does not record that the request sent tools", key)
	}

	withoutTools := parseProviderPreferences([]byte(
		`{"provider":{"require_parameters":true},"messages":[{"role":"user","content":"hi"}]}`))
	if string(withoutTools.canonical()) == string(key) {
		t.Error("a request that sent tools and one that did not share one cache key")
	}

	// Off by default and, when off, not in the key at all.
	off := parseProviderPreferences([]byte(
		`{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`))
	if k := off.canonical(); k != nil {
		t.Errorf("a steer-less request carrying tools changed the cache key: %s", k)
	}
	notArmed := parseProviderPreferences([]byte(`{"provider":{"only":["groq"]}}`))
	if k := notArmed.canonical(); strings.Contains(string(k), "requirements") {
		t.Errorf("a steer without the requirement carried it in the cache key: %s", k)
	}
}

// TestProviderPreferencesCanonicalKeyIsDeterministic pins the map-order
// hazard: the requirement set is a map, encoding/json/v2 does not sort map
// keys, and canonical() feeds both cache keys. A multi-capability request
// must render one key on every parse — two keys mean an identical request
// misses the semantic cache and can be served twice by different providers,
// which is exactly what the steer exists to prevent.
func TestProviderPreferencesCanonicalKeyIsDeterministic(t *testing.T) {
	body := []byte(`{"provider":{"require_parameters":true},` +
		`"messages":[{"role":"user","content":[` +
		`{"type":"text","text":"Summarize the Go memory model."},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}],` +
		`"tools":[{"type":"function","function":{"name":"lookup"}}]}`)

	prefs := parseProviderPreferences(body)
	if len(prefs.Requirements) < 2 {
		t.Fatalf("probe body detected %v, want at least two capabilities to exercise map order", prefs.Requirements)
	}
	first := string(prefs.canonical())
	if first == "" {
		t.Fatal("an armed require_parameters rendered no canonical key bytes")
	}
	for i := 0; i < 40; i++ {
		repeat := parseProviderPreferences(body)
		if got := string(repeat.canonical()); got != first {
			t.Fatalf("canonical key is non-deterministic: parse %d rendered %s, first parse rendered %s", i, got, first)
		}
	}
}

func TestStripProviderPreferencesField(t *testing.T) {
	t.Run("removes the object and keeps everything else", func(t *testing.T) {
		body := []byte(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hi"}],"provider":{"only":["deepseek"]}}`)
		got := string(stripProviderPreferencesField(body))
		if strings.Contains(got, `"provider"`) {
			t.Errorf("stripped body still carries the provider field: %s", got)
		}
		if !strings.Contains(got, "deepseek/deepseek-chat") || !strings.Contains(got, `"hi"`) {
			t.Errorf("stripped body lost request fields: %s", got)
		}
	})
	t.Run("an escaped key spelling is still the object", func(t *testing.T) {
		// "prov\u0069der" is the same member name once JSON escapes are
		// decoded; a literal-byte precheck skips both the steer and the
		// strip for these bodies.
		body := []byte(`{"model":"m","messages":[],"prov\u0069der":{"only":["deepseek"]}}`)
		prefs, stripped := takeProviderPreferences(body)
		if !prefs.active() {
			t.Error("escaped key spelling did not parse the preferences")
		}
		if strings.Contains(string(stripped), "der") && strings.Contains(string(stripped), "only") {
			t.Errorf("escaped key spelling was not stripped: %s", stripped)
		}
		if strings.Contains(strings.ToLower(string(stripped)), "provider") {
			t.Errorf("stripped body still names the provider member: %s", stripped)
		}
		if !strings.Contains(string(stripped), `"model"`) {
			t.Errorf("stripped body lost the model member: %s", stripped)
		}
	})
	t.Run("body without the object is returned untouched", func(t *testing.T) {
		body := []byte(`{"model":"deepseek/deepseek-chat"}`)
		if got := stripProviderPreferencesField(body); string(got) != string(body) {
			t.Errorf("body without the object was rewritten: %s", got)
		}
	})
	// A map round-trip silently rewrites integers past 2^53 and loses the
	// byte stability the exact-prompt cache keys on, so the splice must
	// copy the remaining tokens verbatim and deterministically.
	t.Run("numbers survive verbatim and the output is byte-stable", func(t *testing.T) {
		body := []byte(`{"model":"m","max_tokens":9007199254740993,"seed":18446744073709551615,` +
			`"messages":[{"role":"user","content":"hi"}],"provider":{"only":["deepseek"]}}`)
		got := string(stripProviderPreferencesField(body))
		if !strings.Contains(got, "9007199254740993") {
			t.Errorf("max_tokens was mutated by the strip: %s", got)
		}
		if !strings.Contains(got, "18446744073709551615") {
			t.Errorf("seed was mutated by the strip: %s", got)
		}
		seen := make(map[string]bool, 20)
		for i := 0; i < 20; i++ {
			seen[string(stripProviderPreferencesField(body))] = true
		}
		if len(seen) != 1 {
			t.Errorf("stripped output is not byte-stable: %d distinct results over 20 calls", len(seen))
		}
	})
	t.Run("a nested provider key is not the object", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"user","content":"tell me about the provider"}]}`)
		if got := stripProviderPreferencesField(body); string(got) != string(body) {
			t.Errorf("body without a top-level provider member was rewritten: %s", got)
		}
	})
}

func TestProviderPreferencesFilterCandidates(t *testing.T) {
	// The static capability table defaults Tools to true, so this fixture's
	// "without tools" model is expressed the only way the model editor can
	// still say it: a sparse override that pins tools false for that row.
	providers.InstallModelCapsOverrideLoader(func() (map[string]string, error) {
		return map[string]string{"groq|big-pickle": `{"tools":false}`}, nil
	})
	t.Cleanup(func() {
		providers.InstallModelCapsOverrideLoader(func() (map[string]string, error) {
			return map[string]string{}, nil
		})
		providers.InvalidateModelCapsOverrideCache()
	})
	providers.ReloadModelCapsOverrides()

	// "oa" is both a registry alias (→ openai) and, here, a custom node
	// prefix — the shadowing rule the filter must respect.
	nodes := map[string]string{"myprefix": "my-custom-node", "oa": "oa-node"}
	tests := []struct {
		name       string
		prefs      providerPreferences
		candidates []string
		want       []string
		wantErr    bool
	}{
		{
			name:       "inert prefs pass the list through",
			prefs:      providerPreferences{},
			candidates: []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"},
			want:       []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"},
		},
		{
			name:       "ignore drops the provider",
			prefs:      providerPreferences{Ignore: []string{"deepseek"}},
			candidates: []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"},
			want:       []string{"groq/llama-3.3-70b-versatile"},
		},
		{
			name:       "only keeps the allowlist",
			prefs:      providerPreferences{Only: []string{"groq"}},
			candidates: []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile", "openai/gpt-5"},
			want:       []string{"groq/llama-3.3-70b-versatile"},
		},
		{
			name:       "order is a stable preference, not an allowlist",
			prefs:      providerPreferences{Order: []string{"groq", "deepseek"}},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5", "groq/llama-3.3-70b-versatile"},
			want:       []string{"groq/llama-3.3-70b-versatile", "deepseek/deepseek-chat", "openai/gpt-5"},
		},
		{
			name:       "allow_fallbacks false turns order into a hard allowlist",
			prefs:      providerPreferences{Order: []string{"groq"}, AllowFallbacks: boolPtr(false)},
			candidates: []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"},
			want:       []string{"groq/llama-3.3-70b-versatile"},
		},
		{
			name:       "a hard order nothing survives is an error, not a fall-through",
			prefs:      providerPreferences{Order: []string{"anthropic"}, AllowFallbacks: boolPtr(false)},
			candidates: []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"},
			wantErr:    true,
		},
		{
			name:       "only that matches nothing is an error",
			prefs:      providerPreferences{Only: []string{"anthropic"}},
			candidates: []string{"deepseek/deepseek-chat"},
			wantErr:    true,
		},
		{
			name:       "aliases resolve to the canonical id",
			prefs:      providerPreferences{Ignore: []string{"oa"}},
			candidates: []string{"openai/gpt-5", "groq/llama-3.3-70b-versatile"},
			want:       []string{"groq/llama-3.3-70b-versatile"},
		},
		{
			name:       "a node prefix entry matches its node id",
			prefs:      providerPreferences{Ignore: []string{"my-custom-node"}},
			candidates: []string{"myprefix/some-model", "deepseek/deepseek-chat"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			name:       "a node prefix entry matches the client-facing prefix",
			prefs:      providerPreferences{Ignore: []string{"myprefix"}},
			candidates: []string{"myprefix/some-model", "deepseek/deepseek-chat"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			name:       "an empty candidate list is passed through, not an error",
			prefs:      providerPreferences{Only: []string{"anthropic"}},
			candidates: nil,
			want:       nil,
		},
		{
			// A custom prefix shadows the registry alias table: a node
			// registered under "oa" is not OpenAI, so a steer naming
			// "openai" must not exclude it — and folding the prefix through
			// the alias table is exactly what would do that.
			name:       "an alias-named node prefix is not matched by the registry id",
			prefs:      providerPreferences{Ignore: []string{"openai"}},
			candidates: []string{"oa/some-model", "deepseek/deepseek-chat"},
			want:       []string{"oa/some-model", "deepseek/deepseek-chat"},
		},
		{
			name:       "the literal prefix spelling still excludes the node",
			prefs:      providerPreferences{Ignore: []string{"oa"}},
			candidates: []string{"oa/some-model", "deepseek/deepseek-chat"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// The cap is per axis: $0.15/M input keeps deepseek-chat
			// (0.14) and drops gpt-5 (1.25) while saying nothing about
			// output.
			name:       "max_price drops the entry over the input cap",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(0.15)}},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// deepseek-chat is 0.14/0.28 and gpt-5 is 1.25/10, so a
			// $0.30 output cap leaves deepseek and drops gpt-5 on its
			// output rate alone.
			name:       "max_price drops the entry over the output cap",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Completion: floatPtr(0.30)}},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// An entry the gateway cannot price is refused, not waved
			// through: a ceiling that cannot be checked is not a ceiling.
			name:       "max_price drops the entry it cannot price",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(10)}},
			candidates: []string{"groq/llama-3.3-70b-versatile", "deepseek/deepseek-chat"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// The boundary is inclusive: a model priced exactly at the
			// cap is at or below it and survives.
			name:       "max_price keeps an entry priced exactly at the cap",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(0.14)}},
			candidates: []string{"deepseek/deepseek-chat"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			name:       "a cap every candidate exceeds is an error",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(0.001)}},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5"},
			wantErr:    true,
		},
		{
			// The ceiling composes with the membership rules: the one
			// surviving candidate must satisfy both, not either.
			name: "max_price composes with only",
			prefs: providerPreferences{
				Only:     []string{"deepseek", "openai"},
				MaxPrice: &maxPriceCeiling{Prompt: floatPtr(0.15)},
			},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5", "anthropic/claude-sonnet-4.5"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// A fee-free model prices at zero, so a ceiling — even one
			// written as 0 — lets it through.
			name:       "max_price keeps a free model",
			prefs:      providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(0)}},
			candidates: []string{"groq/big-pickle"},
			want:       []string{"groq/big-pickle"},
		},
		{
			// deepseek-chat keeps tools and big-pickle's override turns tools
			// off, so a request that sent tools drops the member that
			// cannot answer it rather than letting upstream 400 on it.
			name: "require_parameters drops the member without tools",
			prefs: providerPreferences{
				RequireParameters: true,
				Requirements:      map[string]bool{"tools": true},
			},
			candidates: []string{"deepseek/deepseek-chat", "groq/big-pickle"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			// deepseek-chat declares no vision and gpt-5 does, so a request
			// whose trailing turn carries an image keeps only the model that
			// can read it.
			name: "require_parameters keeps only the member that can serve the modality",
			prefs: providerPreferences{
				RequireParameters: true,
				Requirements:      map[string]bool{"vision": true},
			},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5"},
			want:       []string{"openai/gpt-5"},
		},
		{
			// An armed requirement with nothing detected is vacuous, so the
			// request that armed it pays nothing beyond its cache-key bytes.
			name: "an armed requirement with nothing detected passes every member",
			prefs: providerPreferences{
				RequireParameters: true,
				Requirements:      map[string]bool{},
			},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5"},
			want:       []string{"deepseek/deepseek-chat", "openai/gpt-5"},
		},
		{
			// Both filters must be satisfied, not either: the ceiling keeps
			// gpt-5, the requirement keeps deepseek, and the survivor is the
			// one that passes both.
			name: "require_parameters composes with max_price",
			prefs: providerPreferences{
				MaxPrice:          &maxPriceCeiling{Prompt: floatPtr(0.2)},
				RequireParameters: true,
				Requirements:      map[string]bool{"tools": true},
			},
			candidates: []string{"deepseek/deepseek-chat", "openai/gpt-5", "groq/big-pickle"},
			want:       []string{"deepseek/deepseek-chat"},
		},
		{
			name: "a requirement no member satisfies is an error",
			prefs: providerPreferences{
				RequireParameters: true,
				Requirements:      map[string]bool{"videoInput": true},
			},
			candidates: []string{"deepseek/deepseek-chat"},
			wantErr:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.prefs.filterCandidates(tt.candidates, nodes)
			if (err != nil) != tt.wantErr {
				t.Fatalf("filterCandidates() error = %v, wantErr %v", err, tt.wantErr)
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("filterCandidates() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProviderPreferencesAllowsSingle(t *testing.T) {
	nodes := map[string]string{"bn": "openai-compatible-chat-bn"}
	tests := []struct {
		name     string
		prefs    providerPreferences
		provider string
		model    string
		wantErr  bool
	}{
		{
			name:     "no prefs permits anything",
			prefs:    providerPreferences{},
			provider: "deepseek",
			model:    "deepseek-chat",
		},
		{
			name:     "matching only permits",
			prefs:    providerPreferences{Only: []string{"deepseek"}},
			provider: "deepseek",
			model:    "deepseek-chat",
		},
		{
			name:     "outside only is rejected",
			prefs:    providerPreferences{Only: []string{"openai"}},
			provider: "deepseek",
			model:    "deepseek-chat",
			wantErr:  true,
		},
		{
			name:     "ignored provider is rejected",
			prefs:    providerPreferences{Ignore: []string{"groq"}},
			provider: "groq",
			model:    "llama-3.3-70b-versatile",
			wantErr:  true,
		},
		{
			name:     "order alone never rejects a single provider",
			prefs:    providerPreferences{Order: []string{"groq"}},
			provider: "deepseek",
			model:    "deepseek-chat",
		},
		{
			name:     "alias spellings match the canonical id",
			prefs:    providerPreferences{Only: []string{"oa"}},
			provider: "openai",
			model:    "gpt-5",
		},
		{
			// A single-model request on a custom provider node resolves to
			// the node's id, so a steer naming that id must exclude it.
			name:     "a node request is excluded by its node id",
			prefs:    providerPreferences{Ignore: []string{"openai-compatible-chat-bn"}},
			provider: "openai-compatible-chat-bn",
			model:    "some-model",
			wantErr:  true,
		},
		{
			// The prefix the client typed is gone from the resolved id, so
			// matching it too is the difference between excluding and
			// silently failing open.
			name:     "a node request is excluded by the client-facing prefix",
			prefs:    providerPreferences{Ignore: []string{"bn"}},
			provider: "openai-compatible-chat-bn",
			model:    "some-model",
			wantErr:  true,
		},
		{
			name:     "an unrelated prefix does not exclude the node",
			prefs:    providerPreferences{Ignore: []string{"other"}},
			provider: "openai-compatible-chat-bn",
			model:    "some-model",
		},
		{
			// gpt-5 is 1.25/10 on the openai provider, so a $1 input cap
			// refuses it even though nothing else about the steer does.
			name:     "a single model over the input cap is rejected",
			prefs:    providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(1)}},
			provider: "openai",
			model:    "gpt-5",
			wantErr:  true,
		},
		{
			name:     "a single model under the cap is permitted",
			prefs:    providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(1.25)}},
			provider: "openai",
			model:    "gpt-5",
		},
		{
			// deepseek-chat is 0.14/0.28: a $1 input cap passes, a $0.20
			// output cap does not. Both axes, or neither, must be checked.
			name:     "a single model over the output cap is rejected",
			prefs:    providerPreferences{MaxPrice: &maxPriceCeiling{Prompt: floatPtr(1), Completion: floatPtr(0.20)}},
			provider: "deepseek",
			model:    "deepseek-chat",
			wantErr:  true,
		},
		{
			// big-pickle declares no vision, so a request that requires it
			// must not dispatch a model that cannot read it.
			name:     "a single model missing the required parameter is rejected",
			prefs:    providerPreferences{RequireParameters: true, Requirements: map[string]bool{"vision": true}},
			provider: "groq",
			model:    "big-pickle",
			wantErr:  true,
		},
		{
			name:     "a single model carrying the required parameter is permitted",
			prefs:    providerPreferences{RequireParameters: true, Requirements: map[string]bool{"tools": true}},
			provider: "deepseek",
			model:    "deepseek-chat",
		},
		{
			// Armed with nothing detected is vacuous, not fatal: big-pickle
			// would fail a vision requirement, and this request has none.
			name:     "an armed requirement with nothing detected permits",
			prefs:    providerPreferences{RequireParameters: true, Requirements: map[string]bool{}},
			provider: "groq",
			model:    "big-pickle",
		},
		{
			name:     "a requirement outside the detected set is never checked",
			prefs:    providerPreferences{RequireParameters: true, Requirements: map[string]bool{"vision": true}},
			provider: "groq",
			model:    "big-pickle",
			wantErr:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.prefs.allowsSingle(tt.provider, tt.model, nodes)
			if (err != nil) != tt.wantErr {
				t.Fatalf("allowsSingle(%q) error = %v, wantErr %v", tt.provider, err, tt.wantErr)
			}
		})
	}
}

// The static capability table defaults Tools to true and the model editor's
// sparse override is the one place an operator can still switch it off, so the
// tools requirement keeps its fail-closed rejection after the default merge.
func TestProviderPreferencesToolsRequirementRejectsOperatorDisabledTools(t *testing.T) {
	providers.InstallModelCapsOverrideLoader(func() (map[string]string, error) {
		return map[string]string{"groq|big-pickle": `{"tools":false}`}, nil
	})
	t.Cleanup(func() {
		providers.InstallModelCapsOverrideLoader(func() (map[string]string, error) {
			return map[string]string{}, nil
		})
		providers.InvalidateModelCapsOverrideCache()
	})
	providers.ReloadModelCapsOverrides()

	prefs := providerPreferences{
		RequireParameters: true,
		Requirements:      map[string]bool{"tools": true},
	}
	if err := prefs.allowsSingle("groq", "big-pickle", nil); err == nil {
		t.Fatal("allowsSingle accepted a model whose operator override disabled tools")
	}
}

func TestSplitProviderModel(t *testing.T) {
	tests := []struct {
		entry        string
		wantProvider string
		wantModel    string
	}{
		{entry: "deepseek/deepseek-chat", wantProvider: "deepseek", wantModel: "deepseek-chat"},
		{entry: "myprefix/some/model", wantProvider: "myprefix", wantModel: "some/model"},
		{entry: "bare", wantProvider: "bare", wantModel: ""},
	}
	for _, tt := range tests {
		t.Run(tt.entry, func(t *testing.T) {
			provider, model := splitProviderModel(tt.entry)
			if provider != tt.wantProvider || model != tt.wantModel {
				t.Errorf("splitProviderModel(%q) = (%q, %q), want (%q, %q)", tt.entry, provider, model, tt.wantProvider, tt.wantModel)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func TestProviderPreferencesReorder(t *testing.T) {
	nodes := map[string]string{"myprefix": "my-custom-node"}
	candidates := []string{"deepseek/deepseek-chat", "groq/llama-3.3-70b-versatile"}

	t.Run("order moves its provider first, stably", func(t *testing.T) {
		got := providerPreferences{Order: []string{"groq"}}.reorder(candidates, nodes, sortMetrics{})
		if strings.Join(got, ",") != "groq/llama-3.3-70b-versatile,deepseek/deepseek-chat" {
			t.Errorf("reorder() = %v, want the ordered provider first", got)
		}
	})
	t.Run("no order leaves the strategy's ranking untouched", func(t *testing.T) {
		got := providerPreferences{Ignore: []string{"x"}}.reorder(candidates, nodes, sortMetrics{})
		if strings.Join(got, ",") != strings.Join(candidates, ",") {
			t.Errorf("reorder() = %v, want the input order unchanged", got)
		}
	})
	t.Run("a single candidate is returned as-is", func(t *testing.T) {
		got := providerPreferences{Order: []string{"groq"}}.reorder(candidates[:1], nodes, sortMetrics{})
		if len(got) != 1 || got[0] != candidates[0] {
			t.Errorf("reorder() = %v, want the single candidate unchanged", got)
		}
	})
	// A prefix that is also a registry alias is not the registry provider:
	// ranking must not fold it, or the custom node would be ranked as the
	// provider it merely shares a spelling with.
	t.Run("a node prefix is not alias-folded into the registry provider's rank", func(t *testing.T) {
		aliasNodes := map[string]string{"oa": "oa-node"}
		got := providerPreferences{Order: []string{"openai", "deepseek"}}.reorder(
			[]string{"oa/some-model", "deepseek/deepseek-chat"}, aliasNodes, sortMetrics{})
		if strings.Join(got, ",") != "deepseek/deepseek-chat,oa/some-model" {
			t.Errorf("reorder() = %v, want deepseek ranked first and the oa node unranked", got)
		}
	})
	t.Run("the literal prefix spelling still ranks the node", func(t *testing.T) {
		aliasNodes := map[string]string{"oa": "oa-node"}
		got := providerPreferences{Order: []string{"oa", "deepseek"}}.reorder(
			[]string{"deepseek/deepseek-chat", "oa/some-model"}, aliasNodes, sortMetrics{})
		if strings.Join(got, ",") != "oa/some-model,deepseek/deepseek-chat" {
			t.Errorf("reorder() = %v, want the oa node ranked first", got)
		}
	})
}
