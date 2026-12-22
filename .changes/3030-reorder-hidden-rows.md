### Priority reorder respects the filtered status tab

- The connections card renders one status tab at a time, but the reorder chevrons picked their target from the unfiltered pool: with an error/banned row sitting between two active rows, a chevron moved the connection past the hidden row instead of swapping with the visible neighbour, and `isLast` read the unfiltered length so the last visible row kept an enabled down arrow.
- Client: `swapPriority` now works on `tabConnections` via a `tabNeighbor` helper (`web/src/components/connections/reorder.ts`), and the boundary check uses the tab length.
- Server: `POST /api/connections/{id}/reorder` accepts an optional `targetId` and swaps exactly those two rows in the same single SQLite transaction (`Repo.ReorderProviderConnectionsBetween`); direction-based reordering stays as the fallback. The pool read/renumber was factored into shared helpers, behaviour unchanged.
- Tests: Go db tests (cross-hidden-row swap, unknown-peer rejection), handler tests (target path + foreign-provider 400 + direction fallback), `reorder.test.ts` unit tests, and `web/e2e/connectionReorder.test.ts` which drives the real chevrons and fails on `origin/main` (0 pass) and passes with the fix (2 pass).
- Closes #2905.
