### feat(deeprelay): publish the chat ids upstream seeds

Upstream parity: decolua/9router@db83e88b.

- DeepRelay's live catalogue is chat, embedding, image and video on one lane; only the chat-capable ids are seeded. This catalog carried 5 of upstream's 17 chat ids, so a DeepRelay connection could neither list nor route the rest.
- Adds kimi-k3.1-pro, glm-5.3-flash, glm-5.2, qwen3.8-max, qwen3.8-flash, qwen3.7-max, qwen3.7-plus, qwen3.5-9b, minimax-m3.1-flash, muse-spark-open-816b-a42b, muse-glimmer-30b and gpt-oss-120b to the deeprelay catalog with upstream's spellings. Windows resolve through the existing family patterns; muse-glimmer-30b has no row anywhere and lands on the 128000/4096 floor.
- Verified red on base (one "catalog is missing" line per id) and green on branch; gofmt, go vet, the full internal/providers suite including the web catalog parity gate, and all six CROSS_TARGETS pass.