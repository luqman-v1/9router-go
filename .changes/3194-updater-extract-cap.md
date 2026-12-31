### fix(updater): refuse archive entries that exceed the extraction cap
- why: per-entry extraction was unbounded and the checksum runs after extraction, so a crafted archive inside the 150MB download budget expanded before verification (gosec G110)
- what: gate each tar/zip entry on its declared size and limit the read; oversized entries are skipped without allocating
- how verified: cap-override test red under the ungated read (`oversized entry was extracted`), green after; pre-existing tar/zip extraction tests unchanged
