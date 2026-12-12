### fix(headroom): verify the pid image before stop signals it

- The headroom pid file now records `<pid> <exe>`, and a bare number is parsed as an unverifiable claim instead of a live proxy.
- `GetManagedPid` clears the pid file when the claim does not name a live process running the recorded executable, so stop and restart refuse recycled or foreign PIDs.
- `StartHeadroomProxy` records the spawned child's live executable image; an unreadable image leaves the claim bare and fail-closed.
- Regression coverage pins bare PID claims, foreign executable claims, verified claims, paths with spaces, and atomic replacement of the pid file.