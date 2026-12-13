# Evidence — provider model rows at 353px

Recorded from real `9router-go` binaries on ports 20484 and 20485 with temporary
`DATA_DIR`s, Chromium at 353×784, 2026-12-06. The **before** binary is a clean
worktree at `origin/main` (`92fd4bd1`); the **after** binary is this PR head.
Both dashboards were booted fresh with `INITIAL_PASSWORD`, so the databases hold
no operator data. The page is `/dashboard/providers/autoclaw`, which renders the
registry models without a connection.

| File | What it shows |
|---|---|
| `before-353px.png` | Every id chip is squeezed to the repeated prefix (`au…`) by the test/copy/caps/disable icons sharing the line; the model is unidentifiable. |
| `after-353px.png` | The full id (`zai_auto`, `zai_auto-fast`, … `zai_glm-5.3-flashx-legal`) is readable; the actions sit on their own right-aligned row, and the copy button still copies `autoclaw/<model>`. |

The regression test `web/e2e/mobileProviderModels.test.ts` pins both properties:
a chip may not clip its text (`scrollWidth <= clientWidth`), and a row may not
push visible content outside its border. On the base commit the first assertion
fails for `autoclaw/zai_auto` with `clientWidth 39` / `scrollWidth 134`.
