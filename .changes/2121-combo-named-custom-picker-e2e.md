### Added

- A live-Chromium regression test for the Combo model picker: it boots an
  isolated gateway, registers a custom model whose display name differs from
  its id on a provider with a built-in catalog (Kenari `qwen-free` → `Qwen
  Free`), and asserts the picker offers the model beside the catalog with the
  routable value `ki/qwen-free`. #2104 fixed the unit-level filter; this pins
  the same behaviour through the real dashboard — seeds, fetch, modal, search
  and pill rendering — so a refactor of the picker, the modal or the seed
  wiring cannot silently re-break the row.

Refs #2104 (regression test for the merged fix)
