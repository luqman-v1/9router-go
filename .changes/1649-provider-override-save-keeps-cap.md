### fix(dashboard): saving provider headers no longer clears the combo member attempt cap

`SetProviderOverride` replaced a provider's whole `providerOverrides` entry
with `{"headers": …}`. That entry also carries `seatBudgetMs` and
`comboMemberAttemptCap`, so an operator who set a per-provider cap in Settings
and then edited one header in the provider modal silently lost the cap: the
resolver fell back to the global value, with no message on the screen and
nothing in the log.

- **Write side**: the save now merges — it sets or clears the `headers` key and
  leaves its neighbours alone, dropping the entry only when nothing is left in
  it.
- **Read side**: `GetProviderOverride` returned headers only, so the cap and
  seat budget were invisible to any caller reading through it. It now returns
  the whole entry.
- **Proof**: `TestProviderOverridesSaveKeepsCapOverride` and
  `TestProviderOverridesClearKeepsCapOverride` both fail on the previous code
  (`cap after a header save = 3, want 1`; `cap after clear = <nil>, want 2`)
  and pass now.

Found while reviewing #1525: the PR's own resolver test seeded the override
through `UpdateSettingsRaw`, which bypassed the endpoint an operator actually
uses, so the loss was invisible to it.
