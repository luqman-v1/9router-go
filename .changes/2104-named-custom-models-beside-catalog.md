### Fixed

- A custom model registered with a display name different from its id was
  dropped from the Combo model picker whenever its provider had a built-in
  catalog: the catalog-provider branch filtered customs with
  `(name || id) === id`, so Kenari's `qwen-free` → `Qwen Free` vanished beside
  its provider's built-ins and could not be selected into a combo. Custom
  models are now always listed for catalog providers; only the alias
  enumeration stays name-gated, because an operator-defined alias is one row
  by definition. Deduplication and non-LLM filtering are unchanged, and the
  picker value stays routable (`ki/qwen-free`).

Closes #2104
