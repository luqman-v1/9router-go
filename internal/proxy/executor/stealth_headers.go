package executor

import (
	"net/http"
	"net/url"
	"sort"

	"9router/proxy/internal/proxy"
	fhttp "github.com/bogdanfinn/fhttp"
)

var stealthPseudoHeaderOrder = []string{":method", ":authority", ":scheme", ":path"}

func stealthSetOrdered(header fhttp.Header, order []string, values map[string]string) {
	for _, name := range order {
		value, ok := values[name]
		if !ok {
			continue
		}
		header.Append(name, value)
	}
	// Anything the caller supplied that the known order does not name still has
	// to be sent, appended after the ordered set: dropping a header because it
	// is unfamiliar would silently discard request-specific fields.
	named := make(map[string]bool, len(order))
	for _, name := range order {
		named[name] = true
	}
	extra := make([]string, 0, len(values))
	for name := range values {
		if !named[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		header.Append(name, values[name])
	}
}

// stealthProxyFrom recovers the proxy a connection was assigned.
//
// The chat path resolves the pool into the transport before the executor runs,
// so this reads it back rather than looking anything up. An unproxied
// connection yields "" and the client dials direct.
//
// The target is a placeholder: the proxy function is asked for a URL to a
// fixed host, and a pool's answer does not vary by the upstream it is
// relaying to.
func stealthProxyFrom(reference *http.Client, target string) string {
	if reference == nil {
		return ""
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return proxy.ProxyURLForTarget(reference, parsed)
}
