### Playground: replies render as markdown, with the raw text one click away

- A model answer is markdown in practice, and the Playground showed it as
  source text: the asterisks, the backticks and the `-` bullets were all
  visible. The reply is now rendered as markdown, and a `Markdown`/`Raw`
  toggle in the Playground's control row switches between the rendered form
  and the exact text the model wrote. Raw stays available because rendering is
  lossy: the source is what goes back to the model on the next turn and what
  the operator copies.
- The rendering is safe by construction, which matters because a reply is
  untrusted input on the dashboard's own origin, where the session cookie
  lives. `web/src/lib/markdown.ts` escapes raw HTML in the source instead of
  running it, and drops any link or image whose scheme is not http, https or
  mailto — `marked` alone does neither.
- The re-parse during a stream is throttled to 10 renders a second, so a long
  answer costs work proportional to its length rather than to its token count.
- One `.markdown-body` class carries the styling, so a rendered reply reads
  like the changelog and the update notes rather than like a wall of asterisks.
- Verified with `bun test src/lib/markdown.test.ts` (16 unit tests over the
  renderer's escaping and URL rules) and `web/e2e/playgroundMarkdown.test.ts`,
  which drives the real gateway binary in Chromium: the reply renders as
  bold, italic, a list and a link; the raw HTML in the reply appears as text
  and does not execute; and the `Raw` toggle shows the source. The e2e test
  was confirmed to fail on the base commit before the change.
