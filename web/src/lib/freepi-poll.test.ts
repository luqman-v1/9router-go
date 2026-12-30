import { describe, expect, test } from 'bun:test'

import { nextPollDelay, shouldStopPolling } from './freepi-poll'

describe('nextPollDelay', () => {
  test('uses the device interval when there is no retry hint', () => {
    expect(nextPollDelay(5, undefined)).toBe(5)
    expect(nextPollDelay(9, 0)).toBe(9)
  })

  test('falls back to 5s when the device interval is missing', () => {
    expect(nextPollDelay(0, undefined)).toBe(5)
    expect(nextPollDelay(-1, 2)).toBe(5)
  })

  test('treats retry_after as a floor, never a faster cadence', () => {
    expect(nextPollDelay(5, 12)).toBe(12)
    expect(nextPollDelay(20, 3)).toBe(20)
  })

  test('never returns a non-positive delay', () => {
    expect(nextPollDelay(0, 0)).toBe(5)
    expect(nextPollDelay(-5, -2)).toBe(5)
  })
})

describe('shouldStopPolling', () => {
  test('a gone session is terminal regardless of failure count', () => {
    expect(shouldStopPolling(410, 1)).toBe(true)
  })

  test('transient failures are retried below the budget', () => {
    expect(shouldStopPolling(502, 1)).toBe(false)
    expect(shouldStopPolling(0, 5)).toBe(false)
  })

  test('the loop stops once the budget is exhausted', () => {
    expect(shouldStopPolling(502, 6)).toBe(true)
    expect(shouldStopPolling(0, 7)).toBe(true)
  })
})
