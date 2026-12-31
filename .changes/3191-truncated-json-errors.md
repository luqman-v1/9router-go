### fix(translator): classify truncated JSON by error identity, not message text
- why: the rejoin classifier matched decoder message substrings, which §4.E forbids and which dies silently the day a wrapper rewrites the text
- what: `errors.Is(err, io.ErrUnexpectedEOF)` — the v2 decoder's SyntacticError unwraps to it; matched set proven identical for the v2-only caller
- how verified: contract-pinning table test (all v2 truncation shapes, wrapped error, negatives) + full translator suite green
