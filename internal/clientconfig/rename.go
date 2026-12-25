package clientconfig

import (
	"fmt"
	"time"
)

var renameBackoff = []time.Duration{
	10 * time.Millisecond,
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
}

func renameWithRetry(r rootFS, oldRel, newRel string, h hooks) error {
	err := h.rename(r, oldRel, newRel)
	if err == nil || !isRetryableRenameErr(err) {
		return err
	}
	for _, wait := range renameBackoff {
		time.Sleep(wait)
		if err = h.rename(r, oldRel, newRel); err == nil {
			return nil
		}
		if !isRetryableRenameErr(err) {
			return err
		}
	}
	// Only reachable on a platform whose isRetryableRenameErr can be true.
	return fmt.Errorf("file is locked by another program; close it and retry: %w", err)
}
