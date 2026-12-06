### fix(translator): drop unknown Gemini schema fields by construction

`cleanGeminiSchema` removed a hand-maintained **denylist** of JSON-Schema
keywords. Anything the list did not name reached `generateContent`, and Google
rejected the whole request:

```
Unknown name "minContains": Cannot find field
```

So the sanitizer was a treadmill — each new dialect keyword (2020-12
`minContains`/`maxContains`, OpenAPI `externalDocs`/`discriminator`/`xml`,
`$id`/`$anchor`) had to be enumerated only after it had already 400'd in
production.

The strip is now an **allowlist** of the fields the Gemini `Schema` proto
defines (`type, description, enum, items, properties, required, nullable,
minimum, maximum, pattern, propertyOrdering`, plus the integer constraints
`minLength/maxLength/minItems/maxItems` that `parseStringIntConstraints`
coerces). An undefined field is dropped by construction, so no new keyword can
reject a request between releases.

`anyOf`, `oneOf` and `prefixItems` stay in the allowed set: the flattening and
tuple handling below consume them, and stripping them first made the conversion
emit a bare `{"type":"string"}`.

Verification:

```
go test ./internal/translator/ -run TestCleanParametersSchema_DropsKeywords   # red on base, green after
go test ./internal/translator/ ./internal/handlers/chat/ -count=1
     ok  internal/translator (8.7s), internal/handlers/chat (159.0s)
gofmt -l internal/translator/     # empty
go vet ./internal/translator/     # clean
```

Upstream decolua/9router `befb210bf30296579d4f0d1293ddce5ec72a6585`
(`open-sse/translator/formats/gemini.js`).

Closes #1967
