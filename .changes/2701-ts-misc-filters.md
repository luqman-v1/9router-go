### feat(tokensaver): base64-blob, git-diff-lockfile, devserver-requests and npm-ls content filters

Go-original token-saver series (issues #2672-#2675).

- base64-blob: data-URI and mid-line base64 runs of 512+ characters collapse to one elision marker; the run length is the minBase64Run constant the regexes are built from.
- git-diff-lockfile: lockfile hunks (package-lock.json, Cargo.lock, go.sum) in git-diff output collapse to one `+N −N lines elided` counter; empty hunk-body tails ride the span without a sign.
- devserver-requests: next/uvicorn/rails/artisan/python -m http.server/npm run dev access floods collapse per (method,path) run; repeated 4xx/5xx lines stay verbatim as signal.
- npm-ls: npm ls/list/why trees elide deep dependency chains past a depth budget.
- Each filter claims its command when enabled, keeps sub-threshold bodies byte-identical, and carries saver-off controls.
