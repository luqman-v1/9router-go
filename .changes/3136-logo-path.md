### fix(dashboard): reject traversal in the uploaded-logo path

- `HandleServeUploads` answers 404 for a request path carrying `..` before deriving the file name, and no longer opens a path the URL chose. Clears CodeQL `go/path-injection` alert #101.
