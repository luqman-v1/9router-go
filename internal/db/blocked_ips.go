package db

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// ScopeBlockedIPs is the kv scope holding the blocked-IP blacklist.
const ScopeBlockedIPs = "blocked_ips"

// BlockedIPEntry is one row of the blocked-IP blacklist.
type BlockedIPEntry struct {
	IP        string `json:"ip"`
	Country   string `json:"country"`
	BlockedAt string `json:"blockedAt"`
	Reason    string `json:"reason"`
	BlockedBy string `json:"blockedBy"`
}

// normalizeBlockedIP parses and canonicalizes an IP string.
func normalizeBlockedIP(raw string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid ip %q: %w", raw, err)
	}
	return addr.Unmap().String(), nil
}

// ListBlockedIPs returns every entry in the blocked-IP blacklist, ordered by IP
// so the dashboard list is deterministic across calls (kv map iteration order
// is randomized).
func (r *Repo) ListBlockedIPs() ([]BlockedIPEntry, error) {
	kv, err := r.GetKVScope(ScopeBlockedIPs)
	if err != nil {
		return nil, err
	}
	out := make([]BlockedIPEntry, 0, len(kv))
	for _, v := range kv {
		var e BlockedIPEntry
		if err := json.Unmarshal([]byte(v), &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out, nil
}

// BlockIP adds an IP to the blacklist (upsert).
// Loopback and unspecified addresses are refused so stored state matches enforcement.
func (r *Repo) BlockIP(ip, country, reason, by string) (BlockedIPEntry, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return BlockedIPEntry{}, fmt.Errorf("invalid ip %q: %w", ip, err)
	}
	unmapped := addr.Unmap()
	if unmapped.IsLoopback() || unmapped.IsUnspecified() {
		return BlockedIPEntry{}, fmt.Errorf("cannot block loopback or unspecified ip %q", unmapped.String())
	}
	norm := unmapped.String()
	entry := BlockedIPEntry{
		IP:        norm,
		Country:   country,
		BlockedAt: time.Now().UTC().Format(time.RFC3339),
		Reason:    reason,
		BlockedBy: by,
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return BlockedIPEntry{}, fmt.Errorf("marshal blocked ip: %w", err)
	}
	if err := r.SetKV(ScopeBlockedIPs, norm, string(b)); err != nil {
		return BlockedIPEntry{}, err
	}
	return entry, nil
}

// UnblockIP removes an IP from the blacklist.
func (r *Repo) UnblockIP(ip string) error {
	norm, err := normalizeBlockedIP(ip)
	if err != nil {
		return err
	}
	return r.DeleteKV(ScopeBlockedIPs, norm)
}

// IsIPBlocked reports whether an IP is on the blacklist.
func (r *Repo) IsIPBlocked(ip string) (bool, error) {
	return r.IsIPBlockedContext(context.Background(), ip)
}

// IsIPBlockedContext is IsIPBlocked with a request-scoped context: the blocked-IP
// gate runs on every API request, so an abandoned request must free the row lock.
func (r *Repo) IsIPBlockedContext(ctx context.Context, ip string) (bool, error) {
	norm, err := normalizeBlockedIP(ip)
	if err != nil {
		return false, err
	}
	v, err := r.GetKVContext(ctx, ScopeBlockedIPs, norm)
	if err != nil {
		return false, err
	}
	return v != "", nil
}
