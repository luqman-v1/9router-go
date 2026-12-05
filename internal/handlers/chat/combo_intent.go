package chat

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
)

// Intent routing decides what kind of turn a request is before the combo picks a
// member for it, so a prompt asking to refactor an auth flow and a prompt asking
// what a flag is named are not routed identically.
//
// It comes from magpie's Intent routing: "a small model of your choice read each
// new turn, so tests go to the strong model and quick questions to the cheap
// one", with the Routing view showing every decision live.
//
// This file is the decision core — what a label is, how a member declares which
// labels it serves, and what happens when the classifier cannot answer. The
// upstream call that produces the classifier's reply is classifyTurn, a package
// variable so tests can drive the decision without an upstream round trip.

// intentClassifier is the function that reads a turn and answers with a label.
// It is a variable so a test can drive the decision; the production value issues
// one upstream chat request through the same path any other turn takes, so a
// classifier turn is billed through the same per-key budget as any other turn
// rather than being free.
var intentClassifier func(body []byte, vocabulary []string) (reply []byte, err error)

// parseIntentLabel reads one label out of a classifier reply, from the vocabulary
// the operator defined.
//
// The reply is scanned for the first vocabulary label that appears in it, so a
// classifier that answers in prose ("this is a quick question, route it cheap")
// still works, and a fixed-vocabulary answer works too. Anything outside the
// vocabulary is not a label, so a classifier that invents a word cannot route a
// turn somewhere nothing serves.
func parseIntentLabel(reply []byte, vocabulary []string) (string, bool) {
	if len(reply) == 0 || len(vocabulary) == 0 {
		return "", false
	}
	text := strings.ToLower(string(reply))
	for _, label := range vocabulary {
		if label == "" {
			continue
		}
		if strings.Contains(text, strings.ToLower(label)) {
			return label, true
		}
	}
	return "", false
}

// narrowMembersByIntent keeps the combo's members that serve the classified
// label, and reports whether the narrowing changed anything.
//
// Two rules carry the safety:
//
//   - A member that declares no labels serves every label. An unlabelled member
//     is a member an operator has not scoped, and dropping it would remove a
//     candidate the combo relied on.
//   - A label no member serves returns the full list unchanged. A classifier
//     that invents a word, or a vocabulary no member declares, must fail open to
//     today's routing rather than fail the turn.
func narrowMembersByIntent(members []string, labelsByMember map[string][]string, label string) ([]string, bool) {
	if label == "" || len(members) <= 1 || len(labelsByMember) == 0 {
		return members, false
	}
	narrowed := make([]string, 0, len(members))
	for _, m := range members {
		labels, declared := labelsByMember[m]
		if !declared || len(labels) == 0 || servesLabel(labels, label) {
			narrowed = append(narrowed, m)
		}
	}
	// Nothing survives: the label is one no member serves, so the whole combo
	// stays in play rather than the turn failing.
	if len(narrowed) == 0 {
		return members, false
	}
	if len(narrowed) == len(members) {
		return members, false
	}
	return narrowed, true
}

// servesLabel reports whether a member's declared labels cover one label.
func servesLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// labelsFromMembersJSON reads the per-member label declarations a combo carries.
//
// The shape is a JSON object mapping a combo entry ("provider/model") to the
// list of labels it serves: {"openai/gpt-4o":["strong"],"deepseek/v3":["cheap"]}.
// A member absent from it declares no labels and serves every label.
func labelsFromMembersJSON(raw string) (map[string][]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out map[string][]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// intentBodyForClassifier builds the turn a classifier reads: the request's
// messages plus the vocabulary it must answer from, so a classifier that only
// sees the label list cannot route a turn outside it.
func intentBodyForClassifier(body []byte, vocabulary []string) ([]byte, error) {
	var req struct {
		Messages []jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	prompt := struct {
		Messages   []jsontext.Value `json:"messages"`
		Vocabulary []string         `json:"vocabulary"`
	}{Messages: req.Messages, Vocabulary: vocabulary}
	return json.Marshal(prompt)
}

// intentVocabulary is the fixed set of labels an operator defines per combo, in
// the order the classifier is shown them.
func intentVocabulary(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	// Nothing survived the trim, so there is no vocabulary rather than an empty
	// one: a caller checking len() and a caller checking nil agree.
	return out
}
