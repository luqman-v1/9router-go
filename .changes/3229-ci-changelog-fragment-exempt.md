### fix(ci): exempt `chore(deps)` titles from the changelog fragment check

- Adds `chore\(deps\):*` and `chore\(deps-dev\):*` to the exempt-title case in the `Changelog fragment` job (`.github/workflows/ci.yml`). The existing `chore:*` never matched Dependabot titles because `(` precedes `:`, so every `chore(deps)` PR failed that check — with all substantive checks green — and had to be admin-merged (12 PRs in the 2026-12-31 batch, #3209–#3220).
- Parentheses are escaped: an unquoted `(` is a bash `case` syntax error.
- Verified by running the shipped `case` block verbatim from `ci.yml`: `chore(deps):`/`chore(deps-dev):`/`chore:`/`[ImgBot]` titles exempt, `fix(ci):`/`feat:`/ `chore(depsXYZ):` still require a fragment; YAML parses and `actionlint` is clean.
