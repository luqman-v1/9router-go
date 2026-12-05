Move Zed's two-stage auth out of the Zed forwarder.

## User-visible effect

None. A move of declarations between files in one package: every symbol keeps its
name, its package and its behaviour. Verified by the executor and proxy suites,
which pass unchanged.

## The problem

`internal/proxy/executor/zed.go` is 1,165 lines and one of the larger
non-generated Go production files (#1516). #1516's policy is that `>500 LOC` is a
review signal rather than a cut target, and that a split is worth doing only where
there is a real responsibility boundary — so most of this file belongs together.

One block does not. Zed's auth is a two-stage exchange: a long-lived credential is
traded for a short-lived LLM token, the token is trusted until it expires, and a new
one is minted when it does not. That is `zedTokenCacheEntry` and its cache keys,
`zedLLMToken`, `zedMintLLMToken`, `zedTokenExpiry` and `zedDecodeTokenSegment` —
127 lines, none of which depends on how a request is shaped or how a reply is
translated.

With it in place, the file that serves a Zed completion is also a file about
trading credentials for tokens, and neither concern can be read alone.

## The change

`internal/proxy/executor/zed_auth.go` holds the auth exchange; `zed.go` drops from
1,165 to 1,038 lines. The moved code is byte-identical — the diff is a deletion and
an identical insertion, plus each file's import list pruned to what it now uses.

The forwarder, the body builders, the provider-native request shapes and the
response translation all stay where they are, and `zed.go` remains above 500 lines.
That is the policy's point.

## Notes for the next split in this file

The clean way to get a new file's import list right is to copy the source file's
import block verbatim and then prune what the compiler reports as unused — guessing
the packages by hand produced four rounds of "undefined: x" before that. And a
declaration's doc comment moves with it, which is why the extraction starts at the
comment rather than at the `type` or `func` line.
