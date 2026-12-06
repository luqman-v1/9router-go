### Fixed

- Stop `schemeHint` at `:` and match the full scheme prefix against `http`/`https` in `ValidateConnectURL` so pasted credentials like `admin:secret@host://api` or `http:secret@host://api` never leak passwords in `ErrUnsupportedScheme` errors.
