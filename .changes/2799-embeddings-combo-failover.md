### Fixed

- `/v1/embeddings` combo requests now fail over across combo seats: a rate-limited or exhausted first seat no longer returns its error while a healthy sibling seat exists. Only the first 2xx body is committed; nested combos are skipped so walk depth stays bounded.
