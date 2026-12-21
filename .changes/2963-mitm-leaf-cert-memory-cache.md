### perf(misc): cache mitm leaf certificates in memory per server

- `GetCertificate` served every TLS ClientHello from disk: two PEM file reads,
  four parses (PEM decode ×2, `x509.ParseCertificate`, `x509.ParsePKCS8PrivateKey`),
  a PKCS8 re-marshal (`privateKeyToPEM`) and a second `tls.X509KeyPair` parse —
  per handshake, for a fixed 8-domain set. The certificate body moved into
  `(*Server).leafCertificate`, which consults a per-server
  `leafCache sync.Map` (`domain → *tls.Certificate`) first and builds each
  certificate once; the on-disk cache stays the cold path and restarts still
  re-read it.
- Pinned by `TestLeafCertificate_cached` (same SNI twice → same
  `*tls.Certificate` pointer; with the on-disk leaf files deleted the cached
  call still returns the same pointer, proving no disk re-read), RED on the
  pre-fix tree.
