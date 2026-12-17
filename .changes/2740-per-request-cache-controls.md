### Added

- Per-request cache controls (#2687): `X-9Router-Cache: no-cache | bypass | force-refresh | no-store`, `X-9Router-Cache-TTL`, `X-9Router-Cache-Namespace`, plus Portkey force-refresh and TrueFoundry cache-config header aliases. A request may narrow the operator's cache behaviour (skip lookup, skip store, shorten lifetime, segment keys) but never extend it.
