package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

const maxAPIKeyMetadataBytes = 2048

const (
	maxMetadataCustomerIDLen = 128
	maxMetadataTextLen       = 500
	// Typed float64, and compared against the float64 the JSON decoder
	// produces: an untyped int constant here does not fit in a 32-bit int, so
	// the package failed to compile for armv7 and mips, which are the router
	// targets this ships to.
	maxMetadataPriceCents float64 = 100_000_000_000
	// maxMetadataAllowedConnections bounds a lease key's connection
	// allowlist. The list is explicit on purpose (an exclusive lease key
	// without one is refused at the request boundary), and an unbounded
	// list would ride along on every /api/keys response the same way the
	// blob itself does.
	maxMetadataAllowedConnections = 64
)

var metadataBillingCycles = []string{"one-off", "monthly", "quarterly", "yearly"}

var metadataScopesVocabulary = []string{"lease:exclusive"}

var metadataFieldRules = map[string]func(value any) error{
	"customerId":         metadataString(maxMetadataCustomerIDLen),
	"contact":            metadataString(maxMetadataTextLen),
	"notes":              metadataString(maxMetadataTextLen),
	"priceCents":         metadataPriceCents,
	"billingCycle":       metadataBillingCycle,
	"scopes":             metadataScopes,
	"allowedConnections": metadataAllowedConnections,
}

func validateAPIKeyMetadata(meta string) error {
	if meta == "" {
		return nil
	}
	if len(meta) > maxAPIKeyMetadataBytes {
		return errValue(fmt.Sprintf("metadata must be at most %d bytes", maxAPIKeyMetadataBytes))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(meta), &parsed); err != nil || parsed == nil {
		// JSON null parses into a nil map without an error, and a null blob is
		// not bookkeeping anyone can read back.
		return errValue("metadata must be a JSON object")
	}
	// Keys are visited in sorted order so the message names the same field every
	// time; a map's iteration order would otherwise pick a different one on each
	// attempt, which reads like a different problem each save.
	for _, key := range slices.Sorted(maps.Keys(parsed)) {
		rule, ok := metadataFieldRules[key]
		if !ok {
			return errValue(fmt.Sprintf("metadata has unknown key %q (accepted: %s)",
				key, strings.Join(slices.Sorted(maps.Keys(metadataFieldRules)), ", ")))
		}
		if err := rule(parsed[key]); err != nil {
			return errValue(fmt.Sprintf("metadata.%s %s", key, err))
		}
	}
	return nil
}

func metadataString(maxLen int) func(any) error {
	return func(value any) error {
		s, ok := value.(string)
		if !ok {
			return errValue("must be a string")
		}
		if strings.TrimSpace(s) == "" {
			return errValue("must not be empty")
		}
		if len(s) > maxLen {
			return errValue(fmt.Sprintf("must be at most %d characters", maxLen))
		}
		return nil
	}
}

func metadataPriceCents(value any) error {
	cents, ok := value.(float64)
	if !ok || math.IsNaN(cents) || math.IsInf(cents, 0) || math.Trunc(cents) != cents {
		return errValue("must be a whole number of cents")
	}
	if cents < 0 || cents > maxMetadataPriceCents {
		return errValue(fmt.Sprintf("must be between 0 and %.0f", maxMetadataPriceCents))
	}
	return nil
}

func metadataBillingCycle(value any) error {
	s, ok := value.(string)
	if !ok {
		return errValue("must be a string")
	}
	if !slices.Contains(metadataBillingCycles, s) {
		return errValue(fmt.Sprintf("must be one of %s", strings.Join(metadataBillingCycles, ", ")))
	}
	return nil
}

func metadataScopes(value any) error {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return errValue("must be a non-empty array")
	}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || !slices.Contains(metadataScopesVocabulary, s) {
			return errValue(fmt.Sprintf("scopes must be one of %s", strings.Join(metadataScopesVocabulary, ", ")))
		}
	}
	return nil
}

func metadataAllowedConnections(value any) error {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return errValue("must be a non-empty array")
	}
	if len(list) > maxMetadataAllowedConnections {
		return errValue(fmt.Sprintf("must list at most %d connections", maxMetadataAllowedConnections))
	}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return errValue("every entry must be a connection id")
		}
	}
	return nil
}

func validateAPIKeyExpiry(expiresAt string) error {
	if expiresAt == "" {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
		return errValue("expiresAt must be an RFC3339 timestamp such as 2026-12-31T23:59:59Z, or empty for no expiry")
	}
	return nil
}

type errValue string

func (e errValue) Error() string { return string(e) }
