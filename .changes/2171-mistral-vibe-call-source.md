### proxy

- Mistral Vibe requests now carry `metadata.call_source="vibe_code"` so Vibe-scoped keys draw their own allowance instead of the generic api_budget (upstream decolua/9router#e1dbbd82). Only a missing or empty label is filled; an explicit client value and a non-object `metadata` member are preserved untouched. Applied ahead of the Responses early return so both wire shapes carry it.
