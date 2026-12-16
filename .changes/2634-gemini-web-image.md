### feat(gemini-web): publish the image composer model

Upstream parity: decolua/9router@5f925cf9.

- The gemini-web registry declares `gemini-image` (kind image, params n/size); the lane carried only chat ids, so the image composer was unreachable.
- The id is published, classified `image` (chat lists skip it), and pinned with the web-surface capability override the lane already maintains: vision input, image output, tools, the shared 1048576 window — provider-scoped so the web surface's numbers win over the generic `*gemini*image*` pattern.
- The lane test's gemini-level thinking expectation stops at image-kind models (an image model takes no reasoning level — the carve-out is named in the test).
- Verified red on base (the lane contract test fails when the id is published without the override row — the §3.E gate working as intended) and green on branch.
