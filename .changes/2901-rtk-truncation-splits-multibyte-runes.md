### fix(tokensaver): rtk char truncation no longer splits multi-byte runes

- Back the char-truncation cut up to a UTF-8 rune boundary after resolving
  `cutIdx` (`utf8.RuneStart` loop) — `maxChars` is a byte cap, so on CJK tool
  output (3 bytes/char) the cut landed inside a sequence and `json.Marshal`
  substituted U+FFFD into the bytes the model reads. One loop covers both the
  byte-cap cut and the newline cut; on the newline branch it is a no-op.
- Pinned by `TestRTKCharTruncationMultibyteRuneBoundary` (RED on the pre-fix
  tree, GREEN here), alongside the rune-measuring companion already pinned at
  `compact_multibyte_panic_test.go`.
