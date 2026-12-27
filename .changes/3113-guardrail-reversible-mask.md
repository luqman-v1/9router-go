### feat(guardrails): reversible custom-regex masking

- A `mask` action's custom-regex findings write a value-specific stable placeholder (`{{KIND_<first 8 hex of sha256(value)>}}`) instead of the configured static string, and the placeholder→original pairs are filed under the request's session (#3038).
- The outbound tap restores placeholders in buffered and streamed responses — mid-placeholder frame splits included — but only for the session the mask was recorded in; a request without a session never restores.
- Restored values are exempt from re-masking on the way out, so inbound mask and outbound restore compose as one policy.
