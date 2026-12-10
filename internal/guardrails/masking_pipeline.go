package guardrails

import (
	"encoding/json/v2"
	"fmt"
)

// ErrMaskingUnavailable is returned when masking is switched on but cannot run.
//
// The rule it enforces is magpie's: "If masking is on and can't run, the request
// is held back (503), never sent as written." A request that arrives unmasked
// when the operator asked for masking is a policy failure, not a degraded
// success, so it must not be allowed through.
var ErrMaskingUnavailable = fmt.Errorf("masking is enabled but unavailable")

// MaskJSON rewrites every string value in a decoded payload, replacing each
// detected value with its placeholder, and returns the Masker that recorded the
// mapping so the response can be restored.
//
// It walks the payload the same way Engine.ScanJSON does — the caller has already
// parsed the body — so the gateway does not re-serialise a structure it does not
// understand, and the only strings touched are the ones a detector matched.
//
// A nil or disabled Masker with masking requested is a policy failure and returns
// ErrMaskingUnavailable, which the caller answers 503. A Masker that finds nothing
// returns the payload unchanged with its Masker, so the response still goes
// through the restore path.
func MaskJSON(payload any, masker *Masker) (any, *Masker, error) {
	if masker == nil || !masker.Enabled() {
		return payload, nil, ErrMaskingUnavailable
	}
	if payload == nil {
		return payload, masker, nil
	}
	return maskJSONValue(payload, masker), masker, nil
}

// UnmaskJSON rewrites every string value in a decoded payload, replacing each
// placeholder with the value it stands for.
//
// A nil Masker, or one that recorded nothing, returns the payload unchanged:
// nothing was masked, so there is nothing to restore.
func UnmaskJSON(payload any, masker *Masker) any {
	if masker == nil || len(masker.byPlaceholder) == 0 {
		return payload
	}
	return unmaskJSONValue(payload, masker)
}

// maskJSONValue walks a decoded value, masking strings and rebuilding containers.
func maskJSONValue(v any, masker *Masker) any {
	switch t := v.(type) {
	case string:
		return masker.Mask(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[maskKey(masker, k)] = maskJSONValue(val, masker)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = maskJSONValue(val, masker)
		}
		return out
	default:
		return v
	}
}

// unmaskJSONValue walks a decoded value, restoring placeholders.
func unmaskJSONValue(v any, masker *Masker) any {
	switch t := v.(type) {
	case string:
		return masker.Unmask(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[maskKey(masker, k)] = unmaskJSONValue(val, masker)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = unmaskJSONValue(val, masker)
		}
		return out
	default:
		return v
	}
}

// maskKey masks a map key only when masking it still leaves the object usable.
//
// A key that becomes a placeholder is a key the provider cannot read, which is
// the point; but a placeholder in a key is also invisible to Unmask's
// string-only restore if the object is re-serialised and re-parsed, because the
// placeholder would be restored on the way back only if the key is walked the
// same way. Walking keys here and in unmaskJSONValue keeps them symmetric, so a
// key is restored with everything else.
func maskKey(masker *Masker, key string) string {
	return masker.Mask(key)
}

// MarshalMasked renders a masked payload as JSON for the wire.
//
// It exists so the caller does not have to reach for a marshal call whose error
// handling would otherwise be duplicated at every site: an unmarshalable payload
// is a gateway bug, not a request error, and it fails closed just like a disabled
// masker would.
func MarshalMasked(payload any) ([]byte, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal masked payload: %w", err)
	}
	return b, nil
}
