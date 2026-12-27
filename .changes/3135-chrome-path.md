### fix(dashboard): reject `..` in the browser-profile hint of the Chrome/DeepSeek importers

- Both Chrome import handlers refuse a `profile` carrying a path-traversal segment with 400 before the browsercookies discovery stats, reads or copies any path built from it. Clears the 11 `go/path-injection` CodeQL alerts in `internal/browsercookies`.
