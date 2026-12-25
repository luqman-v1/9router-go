package dashboard

import (
	"sync"
	"time"
)

type freePiPendingAd struct {
	ad        freePiAd
	expiresAt time.Time
}

var (
	freePiAdMu    sync.Mutex
	freePiPending = make(map[string]freePiPendingAd, freePiAdEntries)
)

func freePiStorePendingAd(connID string, ad freePiAd) {
	freePiAdMu.Lock()
	defer freePiAdMu.Unlock()

	now := time.Now()
	for k, v := range freePiPending {
		if now.After(v.expiresAt) {
			delete(freePiPending, k)
		}
	}
	if _, exists := freePiPending[connID]; !exists && len(freePiPending) >= freePiAdEntries {
		var oldestKey string
		var oldest time.Time
		for k, v := range freePiPending {
			if oldestKey == "" || v.expiresAt.Before(oldest) {
				oldestKey, oldest = k, v.expiresAt
			}
		}
		delete(freePiPending, oldestKey)
	}
	freePiPending[connID] = freePiPendingAd{ad: ad, expiresAt: now.Add(freePiAdTTL)}
}

func freePiTakePendingAd(connID, adID string) (freePiAd, bool) {
	freePiAdMu.Lock()
	defer freePiAdMu.Unlock()

	pending, ok := freePiPending[connID]
	if !ok {
		return freePiAd{}, false
	}
	if time.Now().After(pending.expiresAt) {
		delete(freePiPending, connID)
		return freePiAd{}, false
	}
	if pending.ad.AdID != adID {
		// A stale id from a previous ad: leave the live one in place.
		return freePiAd{}, false
	}
	delete(freePiPending, connID)
	return pending.ad, true
}

func freePiResetAdsForTest() {
	freePiAdMu.Lock()
	defer freePiAdMu.Unlock()
	freePiPending = make(map[string]freePiPendingAd, freePiAdEntries)
}
