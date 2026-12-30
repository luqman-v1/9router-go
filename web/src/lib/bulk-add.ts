// Bulk-add API-key planner — port of upstream src/shared/utils/bulkAdd.js.
//
// Background: connections are upserted BY NAME, so a generated name that
// collides with an existing connection silently replaces it. planBulkAdd
// gap-fills the smallest free "<base> <n>" against both existing connection
// names and names already assigned earlier in the same batch, so a generated
// name is never reused.

import type { CreateConnectionPayload } from '../api/types'

export interface BulkAddEntry {
  name: string
  apiKey: string
  skipped: boolean
  providerSpecificData?: Record<string, unknown>
}

export interface PlanBulkAddOptions {
  isCloudflareAi?: boolean
}

interface ParsedLine {
  baseName: string
  apiKey: string
  providerSpecificData?: Record<string, unknown>
}

// parseLine turns one pipe-separated bulk line into {baseName, apiKey, ...}.
function parseLine(trimmed: string, opts: PlanBulkAddOptions = {}): ParsedLine | null {
  const { isCloudflareAi = false } = opts

  // Muse keys are the whole "LLM|id|secret" string; splitting on the first pipe
  // truncated the secret. Cloudflare's 3-part form is checked first, so its
  // name|apiKey|accountId line keeps splitting (upstream a199d777d).
  if (!isCloudflareAi && /^LLM\|/i.test(trimmed)) {
    return { baseName: 'LLM', apiKey: trimmed }
  }

  const parts = trimmed.split('|')
  if (isCloudflareAi && parts.length >= 3) {
    // name|apiKey|accountId (apiKey may itself contain pipes)
    const baseName = parts[0].trim()
    const apiKey = parts.slice(1, -1).join('|').trim()
    const accountId = parts[parts.length - 1].trim()
    return { baseName: baseName || 'Key', apiKey, providerSpecificData: { accountId } }
  }

  if (parts.length >= 2) {
    // name|apiKey (apiKey may itself contain pipes)
    const baseName = parts[0].trim()
    const apiKey = parts.slice(1).join('|').trim()
    return { baseName: baseName || 'Key', apiKey }
  }

  // apiKey only — auto-named "Key N"
  return { baseName: 'Key', apiKey: parts[0].trim() }
}

// planBulkAdd parses the pasted lines and assigns collision-free "<base> <n>"
// names, skipping blank lines and lines without a key.
export function planBulkAdd(
  lines: string[],
  existingNames?: string[] | null,
  opts: PlanBulkAddOptions = {}
): BulkAddEntry[] {
  const { isCloudflareAi = false } = opts

  const safeExisting = Array.isArray(existingNames) ? existingNames : []
  const used = new Set(safeExisting.map((n) => (typeof n === 'string' ? n.toLowerCase() : '')))

  const nextIndex = new Map<string, number>()
  const out: BulkAddEntry[] = []
  for (const raw of lines) {
    const line = typeof raw === 'string' ? raw.trim() : ''
    if (!line) continue

    const parsed = parseLine(line, { isCloudflareAi })
    if (!parsed || !parsed.apiKey) continue

    // Names only accumulate, so no earlier gap can reopen within this paste.
    const base = parsed.baseName.toLowerCase()
    let idx = nextIndex.get(base) ?? 1
    let name = `${parsed.baseName} ${idx}`
    while (used.has(name.toLowerCase())) {
      idx += 1
      name = `${parsed.baseName} ${idx}`
    }
    used.add(name.toLowerCase())
    nextIndex.set(base, idx + 1)

    const entry: BulkAddEntry = { name, apiKey: parsed.apiKey, skipped: false }
    if (parsed.providerSpecificData) entry.providerSpecificData = parsed.providerSpecificData
    out.push(entry)
  }
  return out
}

// The bulk endpoint requires providerSpecificData.accountId for
// cloudflare-ai, so bare-key lines keep the single-create path instead of
// failing per row on the endpoint with the error discarded.
export function splitBulkPlan(plan: BulkAddEntry[], provider: string): [BulkAddEntry[], BulkAddEntry[]] {
  if (provider !== 'cloudflare-ai') return [plan, []]
  const bulk = plan.filter((e) => typeof e.providerSpecificData?.accountId === 'string' && e.providerSpecificData.accountId.trim() !== '')
  return [bulk, plan.filter((e) => !bulk.includes(e))]
}

export type ImportResult = { success: number; failed: number; unconfirmed: number; notSent: number }

export async function saveBulkConnections(
  plan: BulkAddEntry[],
  provider: string,
  ignoreRateLimit: boolean,
  save: (connections: CreateConnectionPayload[]) => Promise<{ results: { success: boolean }[] }>,
  progress: (completed: number) => void,
  stopped: () => boolean = () => false,
): Promise<ImportResult> {
  const result = { success: 0, failed: 0, unconfirmed: 0, notSent: plan.length }
  for (let i = 0; i < plan.length && !stopped(); i += 100) {
    const batch = plan.slice(i, i + 100).map(({ name, apiKey, providerSpecificData }) => ({
      provider, authType: 'apikey', name, apiKey, ignoreRateLimit,
      testStatus: 'unknown', providerSpecificData,
    }))
    result.notSent -= batch.length
    try {
      const { results } = await save(batch)
      if (!Array.isArray(results) || results.length !== batch.length ||
          results.some(r => typeof r?.success !== 'boolean')) {
        result.unconfirmed = batch.length
        break
      }
      for (const row of results) {
        if (row.success) result.success++
        else result.failed++
      }
    } catch {
      // A response can be lost after commit. Never replay an uncertain write.
      result.unconfirmed = batch.length
      break
    }
    progress(result.success + result.failed)
  }
  return result
}
