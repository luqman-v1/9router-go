### perf(chat): drop the shared body decode once its last consumer ran
- why: the MB-class decoded map rides the request ctx into panel waits and the stream relay on every lane where its two takers can never match (combo media strip, per-seat rewrites, token-saver rewrites)
- what: `clearChatBodyDecode` + two release points — the combo branch entry and, on every lane, just before the upstream relay; the single-model take/re-stash flow is untouched
- how verified: clear-semantics unit test (peek/take report nothing after clear, fresh install works) + full chat suite green
