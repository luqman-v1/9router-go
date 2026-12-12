### fix(db): run auth and blocked-IP reads on the request context

- API-key lookup and postcard reads accept a request context again, and the auth middleware passes `r.Context()` through.
- The blocked-IP middleware now reads its blacklist with `r.Context()`, so an abandoned connection stops holding that read.
- Verified with a cancellation regression test for each context variant plus the middleware suite.