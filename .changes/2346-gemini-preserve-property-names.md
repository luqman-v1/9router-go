### fix(gemini): preserve tool schema property names through schema cleaning

- A Gemini / Antigravity tool parameter literally named `required` is no longer deleted from the declaration when its schema value is not an object (`true`, `null`, a string, or an array). The cleaner mistook it for a `required` name list pasted into `properties` and promoted its value into the enclosing schema's `required`, dropping the parameter.
- The misplaced-`required` repair now fires only on an array of names, so any other value stays a parameter name: nothing inside a `properties` map is treated as a keyword.
- Non-object property schemas are normalized to `{"type":"string"}` instead of reaching Gemini's protobuf as a bare boolean or null, and `required` entries are deduplicated while filtered to names present in `properties`. Ports decolua/9router `befb210b`.
