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

func normalizeBlockedIP(raw string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid ip %q: %w", raw, err)
	}
	return addr.Unmap().String(), nil
}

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

var blockedIPCacheTTL = 60 * time.Second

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

func (r *Repo) invalidateBlockedIPCache() {
	r.blockedIPsMu.Lock()
	r.blockedIPs = nil
	r.blockedIPsMu.Unlock()
}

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

func (r *Repo) IsIPBlocked(ip string) (bool, error) {
	return r.IsIPBlockedContext(context.Background(), ip)
}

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
