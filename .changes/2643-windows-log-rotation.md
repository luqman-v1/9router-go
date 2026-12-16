### Keep Windows app logs writable through rotation

- Allow log rotation while the Windows append writer is open. Continue writing to the archive after a failed reopen and retry before pruning it.
- Avoid overwriting archives with repeated timestamps. Tests cover collisions, concurrent reopen and close, failed reopen and long Windows paths.
