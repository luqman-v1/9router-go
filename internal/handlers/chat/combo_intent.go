package chat

import (
	"context"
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

func servesLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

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

func (h *ChatHandler) applyIntentRouting(ctx context.Context, comboName string, members []string, body []byte) ([]string, string, bool) {
	if h == nil || h.Repo == nil || comboName == "" || len(members) <= 1 {
		return members, "", false
	}
	if intentClassifier == nil {
		// No classifier is wired: routing degrades to today's behaviour rather
		// than failing a turn over a missing optional component.
		return members, "", false
	}
	model, vocabulary, labelsByMember := h.intentConfigFor(ctx, comboName)
	if model == "" || len(vocabulary) == 0 || len(labelsByMember) == 0 {
		return members, "", false
	}
	// The turn the classifier reads is this request's own messages plus the
	// vocabulary it must answer from, so it classifies what is being asked rather
	// than a description of it.
	turn, err := intentBodyForClassifier(body, vocabulary)
	if err != nil {
		return members, "", false
	}
	reply, err := intentClassifier(turn, vocabulary)
	if err != nil {
		return members, "", false
	}
	label, ok := parseIntentLabel(reply, vocabulary)
	if !ok {
		return members, "", false
	}
	narrowed, changed := narrowMembersByIntent(members, labelsByMember, label)
	return narrowed, label, changed
}

func (h *ChatHandler) intentConfigFor(ctx context.Context, comboName string) (model string, vocabulary []string, labelsByMember map[string][]string) {
	if h.Repo == nil {
		return "", nil, nil
	}
	settings := h.settingsForRequest(ctx)
	if settings == nil {
		return "", nil, nil
	}
	cs, ok := settings.ComboStrategies[comboName]
	if !ok {
		return "", nil, nil
	}
	vocab := intentVocabulary(cs.IntentVocabulary)
	if cs.IntentModel == "" || len(vocab) == 0 {
		return "", nil, nil
	}
	labels, err := labelsFromMembersJSON(cs.IntentMembers)
	if err != nil {
		return "", nil, nil
	}
	return cs.IntentModel, vocab, labels
}
