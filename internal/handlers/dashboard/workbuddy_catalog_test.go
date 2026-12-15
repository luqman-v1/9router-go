package dashboard

import "testing"

// WorkBuddy's /v3/config serves the account catalogue in two spellings and
// marks its non-chat surfaces with tags; both are handled the way upstream's
// normalizeWorkbuddyModels does (decolua/9router 91c02d64).
func TestParseWorkBuddyCatalog(t *testing.T) {
	array := []byte(`{"data":{"models":[
		{"id":"glm-5.2","name":"GLM 5.2"},
		{"id":"hunyuan-image","name":"Image","tags":["text-to-image"]},
		{"id":"glm-5v-turbo","tags":["text-to-image","image-to-image"]}
	]}}`)
	items := parseWorkbuddyCatalog(array)
	if len(items) != 1 {
		t.Fatalf("array catalogue produced %d items, want 1 (media-only filtered)", len(items))
	}
	if items[0].ID != "glm-5.2" || items[0].Name != "GLM 5.2" {
		t.Errorf("item = %+v", items[0])
	}

	keyed := []byte(`{"data":{"models":{
		"kimi-k2.7":{"displayName":"Kimi K2.7"},
		"hunyuan-image":{"displayName":"Image","tags":["text-to-image"]}
	}}}`)
	items = parseWorkbuddyCatalog(keyed)
	if len(items) != 1 {
		t.Fatalf("id-keyed catalogue produced %d items, want 1", len(items))
	}
	if items[0].ID != "kimi-k2.7" || items[0].Name != "Kimi K2.7" {
		t.Errorf("item = %+v", items[0])
	}

	// An untagged media row stays: without tags there is no evidence it is
	// not a chat model.
	untagged := []byte(`{"data":{"models":[{"id":"mystery"}]}}`)
	if items = parseWorkbuddyCatalog(untagged); len(items) != 1 || items[0].ID != "mystery" {
		t.Errorf("untagged row dropped: %+v", items)
	}
	if items[0].Name != "mystery" {
		t.Errorf("name = %q, want the id as fallback", items[0].Name)
	}

	if items = parseWorkbuddyCatalog([]byte(`not json`)); items != nil {
		t.Errorf("garbage produced %+v", items)
	}
}
