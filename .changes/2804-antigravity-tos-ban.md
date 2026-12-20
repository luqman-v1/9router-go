### Fixed
- Park Antigravity accounts on structured `TOS_VIOLATION` responses during local account fallback, without storing the response or appeal link. Generic 403 responses retain their existing handling.
- The quarantine applies on both client lanes and in combos regardless of their configured fallback trigger codes; logs and stored attempt diagnostics receive only the redacted verdict, while a probe still gets the original body for its appeal flow.
- Verified with focused fallback tests covering account-wide selection, both lanes, trigger overrides, probe diagnostics, and a generic 403 control.
