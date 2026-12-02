### fix(ci): one coverage configuration per test run

The Coverage job failed every run — main's own tip included — at the link
step with:

\`\`\`
link: fingerprint mismatch: 9router/proxy/internal/daemon has X,
import from 9router/proxy/cmd/9router-go expecting Y
FAIL 9router/proxy/cmd/9router-go [build failed]
\`\`\`

Without \`-coverpkg\`, one \`go test ./...\` run compiles the packages that
import \`internal/daemon\` in two configurations: instrumented for
\`cmd/9router-go\`'s own coverage build, plain for every other test binary.
The second link fails. \`-coverpkg=./...\` lists every package once, so every
build in the run shares one configuration and the daemon artifact is built a
single way.

Not a cache artifact — reproduced on the pristine tree with a cold build
cache, fixed by the flag on the same tree (only the two known
host-environment tests remain locally, both identical on base):
a running gateway holds the doctor test's port, and the chat package's
local-gateway opt-in test needs a clean host.