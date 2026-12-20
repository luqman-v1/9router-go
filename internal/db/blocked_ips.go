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

// blockedIPCacheTTL bounds how long the in-process blocked-IP set is trusted
// before it is re-read from the kv scope. A var so tests can shorten it.
var blockedIPCacheTTL = 60 * time.Second

// blockedIPSet returns the blocked-IP set, from the in-process cache while it
// is fresh and from the kv scope otherwise. The keys are normalized IPs: every
// writer goes through normalizeBlockedIP.
func (r *Repo) blockedIPSet(ctx context.Context) (map[string]struct{}, error) {
	r.blockedIPsMu.Lock()
	defer r.blockedIPsMu.Unlock()
	if r.blockedIPs != nil && time.Since(r.blockedIPsAt) < blockedIPCacheTTL {
		return r.blockedIPs, nil
	}
	kv, err := r.GetKVScopeContext(ctx, ScopeBlockedIPs)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(kv))
	for k := range kv {
		set[k] = struct{}{}
	}
	r.blockedIPs = set
	r.blockedIPsAt = time.Now()
	return set, nil
}

// invalidateBlockedIPCache drops the in-process set so the next lookup re-reads
// the scope. Called by every writer of the scope in this process.
func (r *Repo) invalidateBlockedIPCache() {
	r.blockedIPsMu.Lock()
	r.blockedIPs = nil
	r.blockedIPsMu.Unlock()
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
	r.invalidateBlockedIPCache()
	return entry, nil
}

// UnblockIP removes an IP from the blacklist.
func (r *Repo) UnblockIP(ip string) error {
	norm, err := normalizeBlockedIP(ip)
	if err != nil {
		return err
	}
	if err := r.DeleteKV(ScopeBlockedIPs, norm); err != nil {
		return err
	}
	r.invalidateBlockedIPCache()
	return nil
}

// IsIPBlocked reports whether an IP is on the blacklist.
func (r *Repo) IsIPBlocked(ip string) (bool, error) {
	return r.IsIPBlockedContext(context.Background(), ip)
}

// IsIPBlockedContext is IsIPBlocked with a request-scoped context: the blocked-IP
// gate runs on every API request, so an abandoned request must free the row lock.
// Reads are served from the in-process set (issue #2836): one scope read per
// TTL instead of one SELECT per request, invalidated by the writers in this
// process and re-read across the TTL for a second process on the same database.
func (r *Repo) IsIPBlockedContext(ctx context.Context, ip string) (bool, error) {
	norm, err := normalizeBlockedIP(ip)
	if err != nil {
		return false, err
	}
	set, err := r.blockedIPSet(ctx)
	if err != nil {
		return false, err
	}
	_, blocked := set[norm]
	return blocked, nil
}
