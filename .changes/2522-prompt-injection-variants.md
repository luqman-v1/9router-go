### ✨ FEATURE — variant-based prompt injection

- A prompt now attaches to a **variant**: a custom name plus exactly one backing provider/model plus its prompt. Requesting the variant name serves that model with the prompt injected; requesting the raw model id serves it without any prompt.
- Every variant resolves through a generated single-member combo of the same name, and create/rename/re-back/delete keep both stores in sync inside one transaction — the generic combo writers sync the variant record too, so a rename or delete from the Combos screen cannot orphan one.
- New dashboard API (`POST/PUT/DELETE /api/variants`) creates, edits and deletes a variant with a validated name, backing model and prompt; a variant name takes the same bare-name collision guards a combo name takes.
- A variant used as a member of another combo does **not** inject: only a direct request for the variant name does.
- Injection order when several rules apply is now explicit on the resolver: global exclude list → key-scoped binding → exact binding on the requested id (combo) → variant → exact bindings and keywords on the forwarded legs (model+key).

Source: 9router-pro v0.5.109-pro.10/pro.11 (operator-behaviour reference per AGENTS.md §1) — **not** upstream parity; no UI is ported.