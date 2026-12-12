### fix(chat): convert Responses combo bodies per non-Responses attempt

- A combo whose first member is Responses-native can now reach a later Chat/Claude member with a proper Chat Completions body instead of leaking `input[]`.
- `tryForwardWithConnection` calls the new `ensureResponsesChatBody` for every member, marking the Responses bridge and custom-tool names for that attempt.
- The conversion stays a no-op for Responses-native upstreams, non-Responses clients, and already-converted Chat bodies.
- Regression coverage pins a Responses-native first member failing to a Chat member, plus unit coverage for the conversion gates.