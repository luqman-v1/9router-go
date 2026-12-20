### ♿ web: Hermes manual-config dialog is a real Modal

- The Hermes **Manual Configuration** dialog hand-rolled its own overlay — the only dialog in the dashboard that skipped `lib/ui/Modal.svelte`, with no Escape handling, so a keyboard user could open it and not close it (issue #2849). It now renders through the shared `<Modal>`: Escape closes it via the topmost-only escape stack, background scroll locks while open, and the backdrop click behaves like every other dialog.
- The hand-rolled header (custom close button) is gone; the file-path/config-snippet content is unchanged.
- Not in this slice: `role="dialog"`/`aria-modal` and a Tab focus trap for dialogs — a gap in the shared `Modal.svelte` component affecting every dashboard dialog, tracked separately rather than changed under this one call site.
- Verified in a real browser (`web/e2e/hermesModalEscape.test.ts`): Escape closes the dialog on the fixed build and did not on the base build; the CLI Tools page suites stay green.
