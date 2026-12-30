// Parser for the raw quota payload a provider returns.
import type { NormalizedQuota } from './types'
import { calculatePercentage } from './format'
import { getModelsByProviderId } from '../../lib/models'

export function parseQuotaData(provider: string, data: unknown): NormalizedQuota[] {
  if (!data || typeof data !== 'object') return []
  const d = data as { quotas?: Record<string, Record<string, unknown>>; message?: string }
  const normalizedQuotas: NormalizedQuota[] = []

  try {
    const prov = (provider || '').toLowerCase()
    switch (prov) {
      case 'github':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      // agy-acp reads the same Google quota RPCs as antigravity (usage.go),
      // so its rows get the same family grouping.
      case 'agy-acp':
      case 'antigravity':
        if (d.quotas) {
          const entries = Object.entries(d.quotas)
          const weeklyKeys = new Set(['gemini_weekly', 'claude_gpt_weekly', 'gemini_argon_weekly', 'argon_weekly'])
          const sessionKeys = new Set(['gemini_session', 'claude_gpt_session', 'gemini_argon_session', 'argon_session'])
          const summaryKeys = new Set([...weeklyKeys, ...sessionKeys])
          const geminiModels = entries.filter(([k]) => k.startsWith('gemini-') && !k.includes('image') && !k.includes('argon'))
          const argonModels = entries.filter(([k]) => k.includes('argon'))
          const claudeModels = entries.filter(([k]) => k.startsWith('claude-'))
          const imageModels = entries.filter(([k]) => k.includes('image'))
          const summaryModels = entries.filter(([k]) => summaryKeys.has(k))
          const otherModels = entries.filter(
            ([k]) =>
              !k.startsWith('gemini-') &&
              !k.startsWith('claude-') &&
              !k.includes('image') &&
              !k.includes('argon') &&
              !summaryKeys.has(k),
          )

          const hasGeminiWeekly = Boolean(d.quotas.gemini_weekly)
          const hasGeminiSession = Boolean(d.quotas.gemini_session)
          const hasArgonWeekly = Boolean(d.quotas.gemini_argon_weekly || d.quotas.argon_weekly)
          const hasArgonSession = Boolean(d.quotas.gemini_argon_session || d.quotas.argon_session)
          const hasClaudeWeekly = Boolean(d.quotas.claude_gpt_weekly)
          const hasClaudeSession = Boolean(d.quotas.claude_gpt_session)

          // 1. Gemini Family
          if (hasGeminiSession) {
            summaryModels
              .filter(([k]) => k === 'gemini_session')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (geminiModels.length > 0) {
            const rep = geminiModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const weeklyResetAt = d.quotas.gemini_weekly?.resetAt
            const isDuplicateOfWeekly =
              hasGeminiWeekly && rep.resetAt === weeklyResetAt && (rep.remainingPercentage ?? 0) === 0
            if (!isDuplicateOfWeekly) {
              normalizedQuotas.push({
                name: 'Gemini (Flash / Pro)',
                modelKey: 'gemini',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Gemini weekly row
          if (hasGeminiWeekly) {
            summaryModels
              .filter(([k]) => k === 'gemini_weekly')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 2. Gemini 4 Argon Family
          if (hasArgonSession) {
            summaryModels
              .filter(([k]) => k === 'gemini_argon_session' || (k === 'argon_session' && !d.quotas?.gemini_argon_session))
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (!hasArgonWeekly && argonModels.length > 0) {
            const rep = argonModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const geminiSession = d.quotas.gemini_session as Record<string, any> | undefined
            const geminiWeekly = d.quotas.gemini_weekly as Record<string, any> | undefined
            const geminiSessionResetAt = geminiSession?.resetAt
            const geminiWeeklyResetAt = geminiWeekly?.resetAt
            const sharesMainGeminiPool =
              (hasGeminiSession && rep.resetAt === geminiSessionResetAt && rep.remainingPercentage === geminiSession?.remainingPercentage) ||
              (hasGeminiWeekly && rep.resetAt === geminiWeeklyResetAt && rep.remainingPercentage === geminiWeekly?.remainingPercentage)

            if (!sharesMainGeminiPool) {
              normalizedQuotas.push({
                name: 'Gemini 4 Argon',
                modelKey: 'gemini-4-argon',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Show Argon weekly row if present
          if (hasArgonWeekly) {
            summaryModels
              .filter(([k]) => k === 'gemini_argon_weekly' || (k === 'argon_weekly' && !d.quotas?.gemini_argon_weekly))
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 3. Claude & GPT Family
          if (hasClaudeSession) {
            summaryModels
              .filter(([k]) => k === 'claude_gpt_session')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          } else if (claudeModels.length > 0) {
            const rep = claudeModels.reduce((min, cur) =>
              (cur[1].remainingPercentage as number ?? 100) < (min[1].remainingPercentage as number ?? 100) ? cur : min,
            )[1]
            const weeklyResetAt = d.quotas.claude_gpt_weekly?.resetAt
            const isDuplicateOfWeekly =
              hasClaudeWeekly && rep.resetAt === weeklyResetAt && (rep.remainingPercentage ?? 0) === 0
            if (!isDuplicateOfWeekly) {
              normalizedQuotas.push({
                name: 'Claude (Sonnet / Opus)',
                modelKey: 'claude',
                used: Number(rep.used) || 0,
                total: Number(rep.total) || 0,
                resetAt: (rep.resetAt as string) || null,
                remainingPercentage: rep.remainingPercentage !== undefined ? Number(rep.remainingPercentage) : undefined,
              })
            }
          }

          // Claude weekly row
          if (hasClaudeWeekly) {
            summaryModels
              .filter(([k]) => k === 'claude_gpt_weekly')
              .forEach(([modelKey, quota]) => {
                normalizedQuotas.push({
                  name: (quota.displayName as string) || modelKey,
                  modelKey,
                  used: Number(quota.used) || 0,
                  total: Number(quota.total) || 0,
                  resetAt: (quota.resetAt as string) || null,
                  remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
                  window: (quota.window as string) || (modelKey.includes('weekly') ? 'weekly' : '5h'),
                })
              })
          }

          // 3. Standalone Image Generation Models
          imageModels.forEach(([modelKey, quota]) => {
            normalizedQuotas.push({
              name: (quota.displayName as string) || modelKey,
              modelKey,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })

          // 4. Other models (only if no summary exists for that pool)
          if (!hasClaudeWeekly && !hasClaudeSession) {
            otherModels.forEach(([modelKey, quota]) => {
              normalizedQuotas.push({
                name: (quota.displayName as string) || modelKey,
                modelKey,
                used: Number(quota.used) || 0,
                total: Number(quota.total) || 0,
                resetAt: (quota.resetAt as string) || null,
                remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              })
            })
          }
        }
        break

      case 'codex':
        if (d.quotas) {
          // The Go backend serializes quotas from a map, whose key order is
          // not stable, so sort into the fixed upstream order rather than
          // letting the rows reshuffle on every refresh.
          Object.entries(d.quotas)
            .sort(
              (a, b) => codexQuotaOrder(a[0]) - codexQuotaOrder(b[0]),
            )
            .forEach(([quotaType, quota]) => {
              let displayName = quotaType
              if (quotaType === 'spark_session') displayName = 'Spark (5h)'
              else if (quotaType === 'spark_weekly') displayName = 'Spark (Weekly)'
              else if (quotaType === 'session') displayName = '5h'
              else if (quotaType === 'weekly') displayName = 'Weekly'
              else if (quotaType === 'review_session') displayName = 'Review (5h)'
              else if (quotaType === 'review_weekly') displayName = 'Review (Weekly)'

              normalizedQuotas.push({
                name: displayName,
                quotaType,
                used: Number(quota.used) || 0,
                total: Number(quota.total) || 0,
                remaining: quota.remaining !== undefined ? Number(quota.remaining) : undefined,
                resetAt: (quota.resetAt as string) || null,
              })
            })
        }
        break

      case 'kiro':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([quotaType, quota]) => {
            normalizedQuotas.push({
              name: quotaType,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'qoder':
      case 'qoder-cn':
      case 'qoder-team':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([quotaType, quota]) => {
            if (quotaType === 'organization' && (!quota || (Number(quota.total) || 0) === 0)) {
              return
            }
            normalizedQuotas.push({
              name:
                quotaType === 'user'
                  ? 'Personal'
                  : quotaType === 'organization'
                    ? 'Organization'
                    : quotaType === 'addOn'
                      ? 'Add-On Promo'
                      : quotaType,
              detailUrl: quota.detailUrl as string | undefined,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'claude':
        if (d.message) {
          normalizedQuotas.push({
            name: 'error',
            used: 0,
            total: 0,
            resetAt: null,
            message: d.message,
          })
        } else if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const used = Number(quota.used) || 0
            const total = Number(quota.total) || 0
            normalizedQuotas.push({
              name,
              used,
              total,
              remaining: quota.remaining !== undefined ? Number(quota.remaining) : Math.max(0, (total || 100) - used),
              remainingPercentage:
                quota.remainingPercentage !== undefined
                  ? Number(quota.remainingPercentage)
                  : calculatePercentage(used, total),
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'vercel-ai-gateway':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'codebuddy-cn':
      case 'codebuddy-intl':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              recurring: quota.recurring !== false,
            })
          })
        }
        break

      case 'grok-cli':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'kimi':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
            })
          })
        }
        break

      case 'deepseek':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              isCreditBalance: quota.isCreditBalance !== undefined ? Boolean(quota.isCreditBalance) : true,
              currency:
                (quota.currency as string) ||
                (name.includes('(') ? name.slice(name.indexOf('(') + 1, name.indexOf(')')) : 'USD'),
            })
          })
        }
        break

      case 'groq':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            })
          })
        }
        break

      case 'ollama':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              isCreditBalance: Boolean(quota.isCreditBalance),
              currency: quota.currency as string | undefined,
              unit: quota.unit as string | undefined,
              unlimited: Boolean(quota.unlimited),
            })
          })
        } else {
          // Ollama Cloud connected but reported no usage limits: show one
          // unknown-status row instead of an empty provider block, so bulk
          // enable and sorting treat it as unknown rather than available.
          normalizedQuotas.push({
            name: 'Usage limits',
            quotaStatus: 'unknown',
            used: 0,
            total: 0,
            emptyMessage: (d.message as string) || 'Ollama Cloud did not report quota data for this connection.',
            message: (d.message as string) || undefined,
          })
        }
        break

      case 'zed':
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            normalizedQuotas.push({
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
              remainingPercentage: quota.remainingPercentage !== undefined ? Number(quota.remainingPercentage) : undefined,
              unlimited: Boolean(quota.unlimited),
            })
          })
        }
        break

      case 'minimax-code':
      case 'minimax-code-global':
        // The service already answers in dashboard shape: a credits balance
        // (isCreditBalance → an amount, not a percentage) plus M Plan rate
        // windows as 0-100 percent rows. Every field is passed through rather
        // than rebuilt, so a window the backend labelled is not relabelled
        // here — and a per-window failure message survives next to the
        // credits row it sits beside.
        if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const row: NormalizedQuota = {
              name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.isCreditBalance !== undefined) row.isCreditBalance = Boolean(quota.isCreditBalance)
            if (quota.currency !== undefined) row.currency = String(quota.currency)
            if (quota.message !== undefined) row.message = String(quota.message)
            normalizedQuotas.push(row)
          })
        }
        break

      case 'gemini-web':
        // The site publishes two windows: a rolling five-hour one and a
        // weekly pool. The order is fixed here because the gateway's map has
        // no order of its own, and a table whose rows move between refreshes
        // reads as a bug.
        if (d.quotas) {
          const GEMINI_WEB_QUOTA_ORDER = ['5h', 'weekly']
          const entries = Object.entries(d.quotas).sort(([a], [b]) => {
            const ia = GEMINI_WEB_QUOTA_ORDER.indexOf(a)
            const ib = GEMINI_WEB_QUOTA_ORDER.indexOf(b)
            return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib)
          })
          entries.forEach(([name, quota]) => {
            const row: NormalizedQuota = {
              name: (quota.displayName as string) || name,
              modelKey: name,
              used: Number(quota.used) || 0,
              total: Number(quota.total) || 0,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.unlimited !== undefined) row.unlimited = Boolean(quota.unlimited)
            normalizedQuotas.push(row)
          })
        }
        break

      default:
        if (d.message && !d.quotas) {
          normalizedQuotas.push({
            name: 'error',
            used: 0,
            total: 0,
            resetAt: null,
            message: d.message,
          })
        } else if (d.quotas) {
          Object.entries(d.quotas).forEach(([name, quota]) => {
            const used = Number(quota.used) || 0
            const total = Number(quota.total) || 0
            const row: NormalizedQuota = {
              name: (quota.name as string) || name,
              used,
              total,
              resetAt: (quota.resetAt as string) || null,
            }
            if (quota.remaining !== undefined) row.remaining = Number(quota.remaining)
            if (quota.remainingPercentage !== undefined) {
              row.remainingPercentage = Number(quota.remainingPercentage)
            }
            if (quota.percentage !== undefined) row.percentage = Number(quota.percentage)
            if (quota.colorPercentage !== undefined) row.colorPercentage = Number(quota.colorPercentage)
            if (quota.percentageIsUsed !== undefined) row.percentageIsUsed = quota.percentageIsUsed === true
            if (quota.emptyMessage !== undefined) row.emptyMessage = (quota.emptyMessage as string) || null
            if (quota.unlimited !== undefined) row.unlimited = Boolean(quota.unlimited)
            if (quota.recurring !== undefined) row.recurring = quota.recurring !== false
            if (quota.isCreditBalance !== undefined) row.isCreditBalance = Boolean(quota.isCreditBalance)
            if (quota.currency !== undefined) row.currency = String(quota.currency)
            if (quota.displayName !== undefined) row.displayName = String(quota.displayName)
            if (quota.quotaType !== undefined) row.quotaType = String(quota.quotaType)
            normalizedQuotas.push(row)
          })
        }
    }
  } catch (error) {
    console.error(`Error parsing quota data for ${provider}:`, error)
    return []
  }

  if (provider?.toLowerCase() === 'claude') {
    const CLAUDE_QUOTA_ORDER: Record<string, number> = {
      'session (5h)': 0,
      'weekly (7d)': 1,
      'weekly fable (7d)': 2,
      'weekly opus (7d)': 3,
      'weekly sonnet (7d)': 4,
    }
    normalizedQuotas.sort(
      (a, b) => (CLAUDE_QUOTA_ORDER[a.name] ?? 99) - (CLAUDE_QUOTA_ORDER[b.name] ?? 99),
    )
    return normalizedQuotas
  }

  const pLower = provider?.toLowerCase()
  if (pLower === 'commandcode' || pLower === 'commandcode-goat' || pLower === 'cmc' || pLower === 'cmc-goat') {
    const COMMANDCODE_QUOTA_ORDER: Record<string, number> = {
      '5-hour limit': 0,
      'Weekly limit': 1,
      'Monthly': 2,
    }
    normalizedQuotas.sort(
      (a, b) => (COMMANDCODE_QUOTA_ORDER[a.name] ?? 99) - (COMMANDCODE_QUOTA_ORDER[b.name] ?? 99),
    )
    return normalizedQuotas
  }

  // Sort quotas according to PROVIDER_MODELS order
  const modelOrder = getModelsByProviderId(provider)
  if (modelOrder.length > 0) {
    const orderMap = new Map(modelOrder.map((m, i) => [m.id, i]))
    normalizedQuotas.sort((a, b) => {
      let keyA = a.modelKey || a.name
      let keyB = b.modelKey || b.name
      if (keyA === 'gemini' || keyA === 'gemini_session') keyA = 'gemini-3.8-flash-high'
      if (keyA === 'claude' || keyA === 'claude_gpt_session') keyA = 'claude-sonnet-4-6'
      if (keyB === 'gemini' || keyB === 'gemini_session') keyB = 'gemini-3.8-flash-high'
      if (keyB === 'claude' || keyB === 'claude_gpt_session') keyB = 'claude-sonnet-4-6'
      const orderA = orderMap.get(keyA) ?? 999
      const orderB = orderMap.get(keyB) ?? 999
      return orderA - orderB
    })
  }

  // Burn-rate fields (issue #2680) ride the raw row keyed by the row's own
  // window key; copy them onto the normalized row so QuotaTable can show the
  // forecast without re-parsing the raw payload.
  if (d.quotas) {
    for (const row of normalizedQuotas) {
      const key = row.modelKey ?? row.quotaType ?? row.name
      const raw = key ? d.quotas[key] : undefined
      if (!raw) continue
      if (typeof raw.burnFractionPerHour === 'number') row.burnFractionPerHour = raw.burnFractionPerHour
      if (typeof raw.burnResetAt === 'string') row.burnResetAt = raw.burnResetAt
      if (typeof raw.burnObservedAt === 'string') row.burnObservedAt = raw.burnObservedAt
    }
  }

  return normalizedQuotas
}

const CODEX_QUOTA_ORDER = [
  'session',
  'weekly',
  'review_session',
  'review_weekly',
  'spark_session',
  'spark_weekly',
]

function codexQuotaOrder(quotaType: string): number {
  const idx = CODEX_QUOTA_ORDER.indexOf(quotaType)
  return idx === -1 ? CODEX_QUOTA_ORDER.length : idx
}
