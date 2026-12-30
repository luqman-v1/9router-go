package dashboard

import "strings"

const (
	// modelIDMaxLength keeps an id short enough to be readable in a config file.
	modelIDMaxLength = 200
	// modelIDSeparators are the characters a reader (and the paste parser) treats as a
	// boundary between ids. An id containing one is a paste that was never split.
	modelIDSeparators = " \t\r\n,;"
	// modelIDReserved are the characters with a meaning in the kv key or syntax:
	// "|" separates key fields. Slashes are allowed for namespaced models
	// (e.g. "deepseek/deepseek-v4-1-flash" or "meta-llama/llama-3.1-70b-instruct").
	modelIDReserved = `|"'` + "`" + `\<>`
)

func invalidModelIDReason(id string) string {
	if id == "" {
		return "empty id"
	}
	if strings.ContainsAny(id, modelIDSeparators) {
		return "whitespace, comma and semicolon separate ids; this id was never split"
	}
	if strings.ContainsAny(id, modelIDReserved) {
		return `an id cannot contain | " ' \ < > or a backtick`
	}
	if strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") {
		return "an id cannot start or end with a slash"
	}
	if strings.Contains(id, "//") {
		return "an id cannot contain consecutive slashes"
	}
	if len(id) > modelIDMaxLength {
		return "an id cannot be longer than 200 characters"
	}
	return ""
}
