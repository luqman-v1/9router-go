### fix(chat): subtract node spend from combo pace/smart windows

- Combo windows now report the quota left after the node's recorded token spend, not the raw configured quota.
- A failed usage read fails open to the configured quota, and remaining spend is clamped at zero.
- Added a real-repository regression test for a fully spent node.