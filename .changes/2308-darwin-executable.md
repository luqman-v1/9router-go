### Fixed

- `proc.Executable` on macOS: the BSD implementation queried `sysctl kern.proc.pathname.<pid>`, which current macOS rejects, so every lookup failed with `no such file or directory` and process identity checks could not see the executable. Darwin has its own implementation over `KERN_PROCARGS2`, with the PID validated before the lookup.
