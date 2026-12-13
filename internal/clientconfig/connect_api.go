package clientconfig

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"github.com/samber/lo"
	"io"
	"net/http"
	"strings"
)

func connectLogin(ctx context.Context, client *http.Client, server string, args connectArgs, opts ConnectOptions, report ConnectReport) (string, string, ConnectReport, error) {
	password := opts.Password
	saved := ""
	if password == "" {
		password = connectSavedPassword(server, opts.Env)
		if password != "" {
			saved = password
		}
	}
	if password == "" {
		pw, err := ReadConnectPassword(PasswordOptions{
			Env:   opts.Env,
			Stdin: opts.Stdin,
			IsTTY: opts.IsTTY,
			Warn:  opts.Out,
		})
		if err != nil {
			return "", "", report, err
		}
		password = pw
	}

	cookie, err := connectDoLogin(ctx, client, server, password)
	if err != nil {
		if saved != "" {
			return "", "", report, fmt.Errorf("%w (saved password may be stale; delete %s or pass %s)",
				err, connectSavedPath(opts.Env), PasswordEnvVar)
		}
		return "", "", report, err
	}
	if args.save && password != saved {
		path, err := connectSavePassword(server, password, opts.Env)
		if err != nil {
			return "", "", report, err
		}
		report.SavedPasswordFile = path
	}

	name := args.keyName
	if name == "" {
		name = connectDefaultKeyName(opts.Env)
	}
	key, err := connectGetOrCreateKey(ctx, client, server, cookie, name)
	if err != nil {
		return "", "", report, err
	}
	return cookie, key, report, nil
}

// connectDoLogin posts the password and returns the session cookie. The body is
// JSON, so the redirect policy's body check is what keeps the password from
// following a cross-origin hop.
func connectDoLogin(ctx context.Context, client *http.Client, server, password string) (string, error) {
	body, err := json.Marshal(struct {
		Password string `json:"password"`
	}{Password: password})
	if err != nil {
		return "", fmt.Errorf("%w: encode login: %w", ErrInvalidURL, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("%w: build login: %w", ErrInvalidURL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := DoConnect(client, req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: login failed (%d)", ErrInvalidURL, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "auth_token" && c.Value != "" {
			return "auth_token=" + c.Value, nil
		}
	}
	return "", fmt.Errorf("%w: login returned no session cookie", ErrInvalidURL)
}

// connectGetOrCreateKey reuses the named key when the server lists it,
// otherwise creates it. Only the name travels; the key never leaves the
// response body.
func connectGetOrCreateKey(ctx context.Context, client *http.Client, server, cookie, name string) (string, error) {
	status, body, err := connectRequest(ctx, client, http.MethodGet, server+"/api/keys", cookie, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("%w: listing API keys failed (%d)", ErrInvalidURL, status)
	}
	var list struct {
		Keys []struct {
			Name     string `json:"name"`
			Key      string `json:"key"`
			IsActive *bool  `json:"isActive"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return "", fmt.Errorf("%w: parse key list: %w", ErrInvalidURL, err)
	}
	for _, k := range list.Keys {
		if k.Name == name && k.Key != "" && (k.IsActive == nil || *k.IsActive) {
			return k.Key, nil
		}
	}
	payload, err := json.Marshal(struct {
		Name string `json:"name"`
	}{Name: name})
	if err != nil {
		return "", fmt.Errorf("%w: encode key create: %w", ErrInvalidURL, err)
	}
	status, body, err = connectRequest(ctx, client, http.MethodPost, server+"/api/keys", cookie, payload)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return "", fmt.Errorf("%w: creating API key failed (%d)", ErrInvalidURL, status)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.Key == "" {
		return "", fmt.Errorf("%w: created key carried no secret", ErrInvalidURL)
	}
	return created.Key, nil
}

// connectServerModels reads the model choices the operator already made on the
// server, one route per selected client. Only model ids are taken — never the
// server's baseUrl or apiKey, which belong to that host.
//
// The cookie is the dashboard session the login just obtained; a caller that
// skipped the login (--api-key) has none, and the route then answers 401 and
// the table stays empty.
func connectServerModels(ctx context.Context, client *http.Client, server, cookie string, adapters []Adapter) map[string]string {
	pairs := lo.FilterMap(adapters, func(a Adapter, _ int) (lo.Entry[string, string], bool) {
		id := a.ID()
		if id == "claude" {
			return lo.Entry[string, string]{}, false // claude takes its models per tier, read by connectClaudeTiers
		}
		m, ok := connectToolModel(ctx, client, server, cookie, id)
		return lo.Entry[string, string]{Key: id, Value: m}, ok
	})
	return lo.FromEntries(pairs)
}

// connectToolModel is one client's own settings route, reduced to the model id
// the operator already chose there. The "9router/" prefix is opencode's, and a
// server that does not answer leaves ok false.
func connectToolModel(ctx context.Context, client *http.Client, server, cookie, id string) (string, bool) {
	status, body, err := connectRequest(ctx, client, http.MethodGet, server+"/api/cli-tools/"+id+"-settings", cookie, nil)
	if err != nil || status != http.StatusOK {
		return "", false
	}
	var resp struct {
		CurrentConfig struct {
			Model string `json:"model"`
		} `json:"currentConfig"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", false
	}
	m := strings.TrimPrefix(resp.CurrentConfig.Model, "9router/")
	return m, m != ""
}

// connectClaudeTiers reads the four Claude tier models the server has set.
func connectClaudeTiers(ctx context.Context, client *http.Client, server, cookie string) map[string]string {
	out := map[string]string{}
	status, body, err := connectRequest(ctx, client, http.MethodGet, server+"/api/cli-tools/claude-settings", cookie, nil)
	if err != nil || status != http.StatusOK {
		return out
	}
	var resp struct {
		CurrentConfig struct {
			Tiers map[string]string `json:"tiers"`
		} `json:"currentConfig"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return out
	}
	for k, v := range resp.CurrentConfig.Tiers {
		if strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	return out
}

// connectRequest is the one send path: build, send through DoConnect, drain.
func connectRequest(ctx context.Context, client *http.Client, method, rawURL, cookie string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: build request: %w", ErrInvalidURL, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := DoConnect(client, req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: read response: %w", ErrInvalidURL, err)
	}
	return resp.StatusCode, b, nil
}
