package oauth

import (
	"net/http"
	"net/url"
	"strings"
)

const defaultCallbackHost = "localhost:8080"

func validRedirectURI(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func requestHost(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		if h := strings.TrimSpace(strings.Split(fwd, ",")[0]); h != "" {
			return h
		}
	}
	if r.Host != "" {
		return r.Host
	}
	return defaultCallbackHost
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		if p := strings.ToLower(strings.TrimSpace(strings.Split(proto, ",")[0])); p == "https" || p == "http" {
			return p
		}
	}
	return "http"
}

// callbackRedirectURI resolves the OAuth callback URL for authorize handlers:
// an explicit ?redirect_uri= wins when valid (mirrors upstream 9router
// route.js), otherwise it is derived from the request host so the callback
// follows wherever the dashboard is served (host + port), e.g.
// http://localhost:20131/callback.
func callbackRedirectURI(r *http.Request) string {
	if v := strings.TrimSpace(r.URL.Query().Get("redirect_uri")); validRedirectURI(v) {
		return v
	}
	return requestScheme(r) + "://" + requestHost(r) + "/callback"
}

func callbackRedirectURIFor(cfg *pkceConfig, r *http.Request) string {
	if cfg != nil && cfg.fixedRedirectURI != "" {
		return cfg.fixedRedirectURI
	}
	return callbackRedirectURI(r)
}

func exchangeRedirectURIFor(cfg *pkceConfig, r *http.Request, camel, snake string) string {
	if cfg != nil && cfg.fixedRedirectURI != "" {
		return cfg.fixedRedirectURI
	}
	return exchangeRedirectURI(r, camel, snake)
}

func exchangeRedirectURI(r *http.Request, camel, snake string) string {
	if v := strings.TrimSpace(camel); v != "" {
		return v
	}
	if v := strings.TrimSpace(snake); v != "" {
		return v
	}
	return requestScheme(r) + "://" + requestHost(r) + "/callback"
}
