import { describe, expect, test } from 'bun:test'
import {
  formatCheckAllSummary,
  getBlockedModelIds,
  isProbeStale,
  latestLiveRequestOutcome,
  parseModelTestVerdict,
  type RequestDetailListRow,
} from './modelCheckAll'

describe('parseModelTestVerdict', () => {
  test('returns ok when res.ok is true', () => {
    const res = parseModelTestVerdict({ ok: true })
    expect(res.status).toBe('ok')
    expect(res.error).toBeNull()
  })

  test('renders the reset time as local time, not a raw RFC3339 stamp', () => {
    const res = parseModelTestVerdict({
      ok: false,
      blocked: true,
      resetAt: '2026-10-09T02:00:00Z',
    })
    expect(res.status).toBe('blocked')
    expect(res.error).toBe(`Blocked (cooldown until ${new Date('2026-10-09T02:00:00Z').toLocaleString()})`)
  })

  test('keeps the gateway error verbatim when the backend sent no stamp', () => {
    const res = parseModelTestVerdict({
      ok: false,
      blocked: true,
      error: 'HTTP 502: upstream error: no available connections for provider: deepseek (all in cooldown)',
    })
    expect(res.status).toBe('blocked')
    expect(res.error).toBe('HTTP 502: upstream error: no available connections for provider: deepseek (all in cooldown)')
  })

  test('falls back to the raw stamp when it is not parseable', () => {
    const res = parseModelTestVerdict({ ok: false, blocked: true, resetAt: 'soon' })
    expect(res.status).toBe('blocked')
    expect(res.error).toBe('Blocked (cooldown until soon)')
  })

  // The backend decides what "blocked" means. Re-deriving it from the error
  // text here is how a model-scoped quota refusal — which never clears by
  // waiting — used to get painted as a cooldown, and how a cooldown worded
  // "rate-limited" or answered with a 404 was missed entirely.
  test('a cooldown sentence without the backend flag stays a failure', () => {
    const res = parseModelTestVerdict({
      ok: false,
      status: 502,
      error: 'HTTP 502: upstream error: no available connections for provider: deepseek (all in cooldown, earliest reset 2026-10-09T03:00:00Z)',
    })
    expect(res.status).toBe('error')
  })

  test('a model-scoped quota 429 stays a failure, not a blocked cooldown', () => {
    const res = parseModelTestVerdict({
      ok: false,
      status: 429,
      error: 'HTTP 429: Rate limit reached for gpt-4 on this account',
    })
    expect(res.status).toBe('error')
    expect(res.error).toBe('HTTP 429: Rate limit reached for gpt-4 on this account')
  })

  test('returns error for standard failure', () => {
    const res = parseModelTestVerdict({
      ok: false,
      status: 404,
      error: 'HTTP 404 Model not found',
    })
    expect(res.status).toBe('error')
    expect(res.error).toBe('HTTP 404 Model not found')
  })
})

describe('formatCheckAllSummary', () => {
  test('returns null message when all models passed', () => {
    const summary = formatCheckAllSummary({
      m1: 'ok',
      m2: 'ok',
    })
    expect(summary.passed).toBe(2)
    expect(summary.failed).toBe(0)
    expect(summary.blocked).toBe(0)
    expect(summary.severity).toBe('ok')
    expect(summary.message).toBeNull()
  })

  test('formats failed models correctly with error severity', () => {
    const summary = formatCheckAllSummary({
      m1: 'ok',
      m2: 'error',
    })
    expect(summary.passed).toBe(1)
    expect(summary.failed).toBe(1)
    expect(summary.blocked).toBe(0)
    expect(summary.severity).toBe('error')
    expect(summary.message).toBe('1 passed · 1 failed — see per-row status.')
  })

  test('formats blocked models correctly with blocked severity and no failed mention', () => {
    const summary = formatCheckAllSummary({
      m1: 'ok',
      m2: 'blocked',
      m3: 'blocked',
    })
    expect(summary.passed).toBe(1)
    expect(summary.failed).toBe(0)
    expect(summary.blocked).toBe(2)
    expect(summary.severity).toBe('blocked')
    expect(summary.message).toBe('1 passed · 2 blocked — see per-row status.')
    expect(summary.message?.includes('failed')).toBe(false)
  })

  test('formats tri-state with both failed and blocked models', () => {
    const summary = formatCheckAllSummary({
      m1: 'ok',
      m2: 'error',
      m3: 'blocked',
    })
    expect(summary.passed).toBe(1)
    expect(summary.failed).toBe(1)
    expect(summary.blocked).toBe(1)
    expect(summary.severity).toBe('error')
    expect(summary.message).toBe('1 passed · 1 failed · 1 blocked — see per-row status.')
  })
})

describe('getBlockedModelIds', () => {
  test('extracts blocked model ids', () => {
    const ids = getBlockedModelIds({
      m1: 'ok',
      m2: 'blocked',
      m3: 'error',
      m4: 'blocked',
    })
    expect(ids).toEqual(['m2', 'm4'])
  })
})

const MODEL_ID = 'seaglass-alpha-free'

describe('latestLiveRequestOutcome + isProbeStale', () => {
  const rows: RequestDetailListRow[] = [
    { provider: 'opencode', model: MODEL_ID, status: 'error', timestamp: '2026-12-08T10:00:05.000Z' },
    { provider: 'opencode', model: MODEL_ID, status: 'success', timestamp: '2026-12-08T10:00:00.000Z' },
  ]
  const probeAt = Date.parse('2026-12-08T10:00:02.000Z')

  test('a newer real failure marks the probe stale', () => {
    const outcome = latestLiveRequestOutcome(rows, 'opencode', MODEL_ID)
    expect(outcome?.status).toBe('error')
    expect(isProbeStale(outcome, probeAt)).toBe(true)
  })

  test('a failure older than the probe never paints stale', () => {
    const older: RequestDetailListRow[] = [
      { provider: 'opencode', model: MODEL_ID, status: 'error', timestamp: '2026-12-08T09:59:00.000Z' },
    ]
    expect(isProbeStale(latestLiveRequestOutcome(older, 'opencode', MODEL_ID), probeAt)).toBe(false)
  })

  test('another provider sharing the model id never matches', () => {
    expect(latestLiveRequestOutcome(rows, 'deepseek', MODEL_ID)).toBeNull()
    expect(latestLiveRequestOutcome(rows, 'opencode', 'other-model')).toBeNull()
  })

  test('canceled rows are skipped, not read as model failures', () => {
    const withCanceled: RequestDetailListRow[] = [
      { provider: 'opencode', model: MODEL_ID, status: 'canceled', timestamp: '2026-12-08T10:00:09.000Z' },
      ...rows,
    ]
    expect(latestLiveRequestOutcome(withCanceled, 'opencode', MODEL_ID)?.status).toBe('error')
  })

  test('newest success wins over an older failure', () => {
    const reordered: RequestDetailListRow[] = [rows[1], rows[0]]
    const outcome = latestLiveRequestOutcome(reordered, 'opencode', MODEL_ID)
    expect(outcome?.status).toBe('success')
    expect(isProbeStale(outcome, probeAt)).toBe(false)
  })

  test('no probe time or unparseable stamps never paint stale', () => {
    const outcome = latestLiveRequestOutcome(rows, 'opencode', MODEL_ID)
    expect(isProbeStale(outcome, undefined)).toBe(false)
    expect(isProbeStale({ status: 'error', at: 'not-a-date' }, probeAt)).toBe(false)
    expect(isProbeStale(null, probeAt)).toBe(false)
  })
})
