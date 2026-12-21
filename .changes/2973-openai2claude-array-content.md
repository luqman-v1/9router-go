### Fixed

- **translator**: `TranslateOpenAIToClaude` no longer 502s when an upstream answers the non-streaming Chat Completions wire with array-shaped content parts (Mistral non-stream, several gateways). `OpenAIRespMsg.Content` decodes as `any` and the text is derived through the existing `extractContentString` helper, mirroring the streaming lane's tolerance. Verified: focused test red on base (`json: unable to unmarshal JSON array into Go string within "/choices/0/message/content"`), green after; translator + executor + handlers/chat suites; all six `CROSS_TARGETS` cgo-off builds.
