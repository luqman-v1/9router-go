### fix(qoder): PAT auth/quota, model routing, queue handling and live CLI version

Closes #2801.

- Resolve Personal Access Tokens before the missing-userId guard so the
  job-token exchange can recover the account id; non-PAT credentials still fail
  before any network call.
- Quota tracker: exchange PAT for a job token before calling
  `/api/v2/quota/usage` (intl and CN). The quota endpoint rejects raw PATs with
  `401 TOKEN_EXPIRE`, which previously surfaced as “Qoder authentication
  expired. Please re-authorize this connection.” with no quota values.
- Preserve `model_config.source` in the Qoder chat payload. Dropping it made
  Qoder ignore the selected model and fall back to Qwen3-Max; live COSY probes
  route `dfmodel` → DeepSeek, `jmodel` → StepFun, `qmodel_latest` → Alibaba,
  and `cmodel` → upstream HTTP 416 `intention_rejected`.
- Follow npm `@qoder-ai/qodercli/latest` (6h TTL, 10m retry, 3s timeout,
  `QODER_CLI_VERSION` pin, bundled fallback `1.2.1`) and use it for COSY
  headers/payload, PAT exchange, probe User-Agent and chat `business.version`.
  RE basis: qodercli 1.2.1 Linux binary (`Cosy-Version` from compiled
  `zC="1.2.1"`, `client_type=5`, `Cosy-MachineOS=x86_64_linux`).
- Cap the Qoder model-queue default wait from 600s to 120s, below the 180s
  client timeout, so a busy `p4`/`RESOURCE_LIMIT` lane returns a retryable 503
  instead of hanging until the caller disconnects (`QODER_MODEL_QUEUE_MAX_WAIT_MS`
  still overrides it).
- Add a Qoder COSY-queue HTTP fallback for `p4` responses on the intl region:
  signed Aliyun HTTPDNS resolution plus `POST /model/v1/chat/completions` on the
  model-server host, with a negative-result cache for hosts without an A record.
  This surface is reverse-engineered from qodercli-wake 1.1.58 (outside the
  AGENTS.md §1 sanctioned references) and is dormant unless
  `QODER_MODEL_SERVER_HOST` overrides the host or Qoder publishes HTTPDNS A
  records; at probe time `api2-v2.qoder.sh` had none. The empty-IP cache (TTL
  5m) is what keeps the dormant path cheap. CN credentials never leave their
  region because the fallback is intl-only.
- Web catalog: label `qmodel_latest` as Qwen4-Max, add `jmodel` (Step-5), and
  back both with Qoder capability rows at their 1M upstream surface window.
