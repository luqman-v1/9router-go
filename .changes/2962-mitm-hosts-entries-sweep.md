### fix(misc): sweep all mitm /etc/hosts entries on Disable

- Tag every redirect line `hostsEntries` writes with `# 9router-mitm`
  (`127.0.0.1 <domain> # 9router-mitm`) and switch `RemoveHostsEntries` to a
  marker-range delete (`/^# 9router-mitm$/,/^# end 9router-mitm$/d`). Deleting
  only the marker lines used to strand the eight bare `127.0.0.1 <domain>`
  entries in `/etc/hosts` after Disable — the OS kept resolving all tool
  domains to a dead localhost port until an operator hand-edited the file, and
  Enable/Disable cycles stacked duplicate blocks.
- The range form also sweeps the untagged bare lines written by older
  versions, so the first Disable after upgrade cleans up legacy stranded
  entries.
- Pinned by `TestHostsEntries_tagged` (every emitted line sweepable) and
  `TestRemoveHostsEntries_sweepsLegacyBlock` (temp hosts file: legacy block +
  duplicated current block → nothing survives), RED on the pre-fix tree.
