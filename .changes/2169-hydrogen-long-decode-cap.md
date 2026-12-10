### translator

- Gemini 4 Hydrogen long-decode output cap raised from 256,000 to 1,048,576 (upstream decolua/9router#109e4816, GEMINI_LONG_DECODE_MAX_OUTPUT). Requests between 256k and 1M are no longer truncated before dispatch; the cap still clamps above 1,048,576, and non-Hydrogen models keep the 65,536 Antigravity ceiling.
