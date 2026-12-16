### fix(commandcode): send CLI version 1.96.1 in the identity header

Upstream parity: decolua/9router@de47e14a (v0.6.3).

- The provider registry's static identity headers move from command-code@1.88.5 to 1.96.1; the gateway still advertised 1.88.5, presenting a stale CLI identity to api.commandcode.ai.
- `x-command-code-version` default is now 1.96.1 with the comment citing the upstream commit; the other static headers, the dynamic `x-project-slug` / `x-session-id` headers, and configured overrides are untouched.
- Verified red on base (`x-command-code-version = "1.88.5", want "1.96.1"`) and green on branch with `TestForwardCommandcodeSendsCurrentCLIVersion`; the package suite passes.
