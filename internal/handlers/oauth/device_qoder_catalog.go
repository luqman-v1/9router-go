package oauth

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy/executor"
)

const qoderPostLoginCatalogTimeout = 10 * time.Second

func refreshQoderCatalogAfterDeviceLogin(ctx context.Context, provider string, t deviceTokens) {
	refreshQoderCatalogWithDoer(ctx, provider, t, qoderDeviceCatalogDoer)
}

func refreshQoderCatalogWithDoer(ctx context.Context, provider string, t deviceTokens, do executor.QoderDoer) {
	if provider != "qoder" && provider != "qoder-cn" && provider != "qoder-team" {
		return
	}
	token := t.access
	// A device login mints a dt- token; a PAT cannot sign COSY requests and
	// has no place in this path.
	if token == "" || executor.IsQoderPAT(token) {
		return
	}
	userID := strVal(t.extra, "userId")
	if userID == "" {
		// The COSY signature is bound to the account's user id. Without one
		// the catalog cannot be fetched; the login itself still stands and
		// chat will surface the re-authorize message on first use.
		return
	}
	creds := executor.QoderCosyCreds{
		UserID:    userID,
		AuthToken: token,
		MachineID: strVal(t.extra, "machineId"),
	}
	ctx, cancel := context.WithTimeout(ctx, qoderPostLoginCatalogTimeout)
	defer cancel()
	if err := executor.RefreshQoderCatalog(ctx, do, creds, executor.QoderRegionOf(provider)); err != nil {
		log.Warn("oauth", "qoder post-login catalog refresh failed", "provider", provider, "error", err)
	}
}

var qoderDeviceCatalogDoer executor.QoderDoer = func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := deviceClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, out, nil
}
