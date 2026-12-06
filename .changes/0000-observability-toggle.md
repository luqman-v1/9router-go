### fix(web): make the observability toggle drive the mode setting

The Settings card wrote `enableObservability` on every save, but nothing in the
Go backend ever read it: `shouldLogRequestDetail` gates request-detail rows on
`observabilityMode` alone. The switch therefore flipped and persisted while
having no effect, and it could disagree with the mode select directly below it.

The toggle is now the master switch over `observabilityMode` it visually
represents: unchecked means `off`, checking it restores `full` (or keeps
`errors_only`). The saved payload derives `enableObservability` from the mode so
the stored field stays truthful for any other reader, and the separate dead
state variable is gone.

Verification:

```
cd web && bun run check:svelte   # 0 errors
cd web && bun run lint           # clean
cd web && bun run build          # ok
cd web && bun test e2e/tmpObservability.test.ts  # toggle -> off -> save -> reload -> on -> save
```
