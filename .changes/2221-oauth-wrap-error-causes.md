### fix(oauth): wrap decode and decrypt error causes

- OAuth decode, decrypt, and ECDH failures now wrap the underlying error instead of formatting it with `%v`.
- Muse mint failures wrap both the transient marker and the transport error.
- Verified with a regression test that inspects the wrapped `base64.CorruptInputError`.