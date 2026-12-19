### fix(qoder): resolve PAT userId before signing and follow latest CLI version

- Resolve Personal Access Tokens before the missing-userId guard so the job-token exchange can recover the account id; non-PAT credentials still fail before any request.
- Follow npm `@qoder-ai/qodercli/latest` (6h TTL, 10m retry, 3s timeout, `QODER_CLI_VERSION` pin, bundled fallback `1.2.1`) and use it for COSY headers/payload, PAT exchange, probe User-Agent, and chat `business.version`.
- RE basis: qodercli 1.2.1 Linux binary (`Cosy-Version` from compiled `zC="1.2.1"`, `client_type=5`, `Cosy-MachineOS=x86_64_linux`).
