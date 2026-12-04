### refactor(executor): split the Grok web tool registry from selection and markup parsing

`internal/proxy/executor/grok_web_tools.go` was 912 LOC covering three stages
of the same pipeline, each of which can be read without the others. The
package already keeps Grok lanes apart (`grok_web.go`, `grok_web_media.go`,
`grok_web_transport.go`), so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `grok_web_tools.go` | 388 | Declaring what the client offers: `grokClientTool`/`grokToolRegistry`, the message-text extractors, `grokSemanticToolKey`, `grokGetExecutedToolState`, the schema helpers, `grokBuildToolRegistry`, the nine `grokIs*`/`grokWants*` classifiers, `grokBaseToolOrderScore`, `grokOrderedTools` |
| `grok_web_tools_select.go` | 346 | Choosing what to call: `grokBuildClientToolManifest`, `grokBuildMessage`, the arg-coercion helpers (`grokFirstString`, `grokArgString`, `grokDefaultRequiredValue`), `grokAdaptArguments`, `grokToolScore`, `grokPickDeclaredTool` |
| `grok_web_tools_markup.go` | 205 | Reading the reply: `grokCallID`, the `grokOpenAIToolCall` types, `grokMapNativeToolCard`, `grokFindTagBlocks`, `grokNormalizeArbitraryArgs`, `grokParseClientToolCallMarkup`, `grokHasOpenToolCallMarkup`, `grokStripToolCallMarkup` |

No behavior, tool-ordering rule, score weight, or markup token change.
Declaration set 42→42; the non-blank line multiset is identical apart from the
two extra `package`/`import` headers.

The registry and the classifiers stay with each other: a `grokIsTerminalTool`
that lost the property list it reads is a classification that silently stops
matching, and the tests would only catch it for the exact tool names they
enumerate.

Refs #1516
