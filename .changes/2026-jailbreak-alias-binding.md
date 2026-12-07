### fix(jailbreak): arm bindings written under a provider alias

An exact binding stored under a provider alias (`cmc-goat/…`) never matched the
canonical id the request path forwards (`commandcode-goat/…`), so the bound
preset was silently never applied. The ruleset now files each binding under its
canonical-provider id as well; a literal binding always wins over the expansion.
A test whose control reused the armed leg model now varies the leg too.
