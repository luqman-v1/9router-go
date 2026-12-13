package tunnel

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"reflect"
	"strings"
)

func cfRequestEnvelope(ctx context.Context, method, path, token string, body any) (cfEnvelope, error) {
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return cfEnvelope{}, fmt.Errorf("tunnel.cfRequestEnvelope: marshal: %w", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}

	req, err := http.NewRequestWithContext(ctx, method, cloudflareAPIBase+path, reader)
	if err != nil {
		return cfEnvelope{}, fmt.Errorf("tunnel.cfRequestEnvelope: build: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := cfClient.Do(req)
	if err != nil {
		return cfEnvelope{}, fmt.Errorf("tunnel.cfRequestEnvelope: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	var env cfEnvelope
	if err := json.Unmarshal(readLimited(resp.Body), &env); err != nil {
		return cfEnvelope{}, fmt.Errorf("tunnel.cfRequestEnvelope: decode %s %s: %w", method, path, err)
	}
	if !env.Success {
		if len(env.Errors) > 0 {
			return cfEnvelope{}, fmt.Errorf("cloudflare api %s %s: %s (code %d)", method, path, env.Errors[0].Message, env.Errors[0].Code)
		}
		return cfEnvelope{}, fmt.Errorf("cloudflare api %s %s: rejected without a reason", method, path)
	}
	return env, nil
}

func cfRequest(ctx context.Context, method, path, token string, body any, out any) error {
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("tunnel.cfRequest: marshal: %w", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}

	req, err := http.NewRequestWithContext(ctx, method, cloudflareAPIBase+path, reader)
	if err != nil {
		return fmt.Errorf("tunnel.cfRequest: build: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := cfClient.Do(req)
	if err != nil {
		return fmt.Errorf("tunnel.cfRequest: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw := readLimited(resp.Body)

	var env cfEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("tunnel.cfRequest: decode %s %s: %w", method, path, err)
	}
	if !env.Success {
		if len(env.Errors) > 0 {
			return fmt.Errorf("cloudflare api %s %s: %s (code %d)", method, path, env.Errors[0].Message, env.Errors[0].Code)
		}
		return fmt.Errorf("cloudflare api %s %s: rejected without a reason", method, path)
	}

	// The envelope is decoded twice: once for the success flag and the error
	// list, once for the caller's own type. A single pass cannot do both,
	// because encoding/json/v2 has no RawMessage to hold the undecoded payload
	// — a []byte field would be read as base64, not as JSON.
	if out != nil && env.Result != nil {
		resultJSON, err := json.Marshal(env.Result)
		if err != nil {
			return fmt.Errorf("tunnel.cfRequest: re-encode result of %s %s: %w", method, path, err)
		}
		if err := json.Unmarshal(resultJSON, out); err != nil {
			return fmt.Errorf("tunnel.cfRequest: decode result of %s %s: %w", method, path, err)
		}
	}
	return nil
}

// readLimited caps the response body so a misbehaving endpoint cannot exhaust
// memory while the enable request is waiting on it.
func readLimited(r interface{ Read([]byte) (int, error) }) []byte {
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	for buf.Len() < 4*1024*1024 {
		n, err := r.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
		}
		if err != nil {
			break
		}
	}
	return buf.Bytes()
}

// appendPage merges one page of results into the caller's slice pointer.
//
// The envelope's result arrives as `any`, so the page is re-encoded and decoded
// into a fresh slice of the destination's element type, then appended. That
// round trip is the cost of encoding/json/v2 having no RawMessage to hold an
// undecoded payload; it happens once per page, on a path that already made a
// network call.
func appendPage(page any, out any) (int, error) {
	if page == nil {
		return 0, nil
	}
	raw, err := json.Marshal(page)
	if err != nil {
		return 0, fmt.Errorf("tunnel.appendPage: re-encode: %w", err)
	}

	// out is a pointer to a slice. Reflect on it so the page is appended to
	// whatever is already there instead of replacing it.
	dst := reflect.ValueOf(out)
	if dst.Kind() != reflect.Pointer || dst.Elem().Kind() != reflect.Slice {
		// Not a slice destination: decode directly, which covers the
		// single-object case.
		if err := json.Unmarshal(raw, out); err != nil {
			return 0, err
		}
		return 1, nil
	}

	pageVal := reflect.New(dst.Elem().Type())
	if err := json.Unmarshal(raw, pageVal.Interface()); err != nil {
		return 0, fmt.Errorf("tunnel.appendPage: decode page: %w", err)
	}
	dst.Elem().Set(reflect.AppendSlice(dst.Elem(), pageVal.Elem()))
	return pageVal.Elem().Len(), nil
}

// cfPageSize is the page size used for list lookups. Cloudflare's default is
// 25, which silently truncates an account with more zones than that: the zone
// the operator wants is on page 2 and the lookup reports it as missing.
const cfPageSize = 100

// cfMaxPages bounds the pagination walk. A malformed total_count must not turn
// into an unbounded loop against a rate-limited API.
const cfMaxPages = 100

// listAllPages walks a paginated Cloudflare list endpoint and returns every
// result. The envelope carries the total in result_info, so the loop stops when
// it has collected that many, when a page appends zero items, or when no
// pagination metadata indicates a partial page.
func listAllPages(ctx context.Context, token, path string, out any) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page <= cfMaxPages; page++ {
		// The envelope is fetched on its own so the result payload stays
		// undecoded for appendPage to merge. Handing cfRequest an envelope
		// struct instead would make it decode an array into a struct.
		paged := fmt.Sprintf("%s%spage=%d&per_page=%d", path, sep, page, cfPageSize)
		env, err := cfRequestEnvelope(ctx, http.MethodGet, paged, token, nil)
		if err != nil {
			return err
		}
		n, err := appendPage(env.Result, out)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if env.Info.TotalCount > 0 {
			if env.Info.Page*env.Info.PerPage >= env.Info.TotalCount {
				return nil
			}
			continue
		}
		if env.Info.PerPage == 0 || n < env.Info.PerPage {
			return nil
		}
	}
	return nil
}

// ResolveAccountID finds the account a token can act on. An explicit id is
// preferred; otherwise the first reachable account is used, because asking the
// operator for an id they have to look up is friction the API can remove.
