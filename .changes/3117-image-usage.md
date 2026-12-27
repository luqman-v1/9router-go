### Usage

- Zero-token image requests stay visible in recent activity (no 0,0 filter or same-minute dedup for image endpoints) and the codex image lane records a zero-token success row when the upstream reports no usage — every completed image request is billed and countable (upstream decolua/9router@d7e1bdabb parity).
