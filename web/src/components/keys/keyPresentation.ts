// Presentation helpers for one API key: its label, its masked secret, whether
// it is live, how its budget reads, and the badges that summarise its policy.
//
// Every function here is a pure function of an APIKey. That is the reason the
// file exists: the table component holds thirteen pieces of rune state, and
// these helpers touch none of it, so they can be read and changed without
// loading 450 lines of reveal timers, batch selection and optimistic UI.

import type { APIKey } from '../../api/client'

export interface PolicyBadge {
  label: string
  tone: 'info' | 'danger'
}

export function secretOf(k: APIKey): string {
  return k.key || ''
}

export function isRevealable(k: APIKey): boolean {
  return secretOf(k) !== ''
}

export function keyLabel(k: APIKey): string {
  return k.name || k.keyDisplay || k.id
}

// The mask keeps the secret's exact length.
//
// It used to collapse everything between the first six and last four
// characters into a fixed run of six bullets, which told the reader two
// things it had no business knowing: that the secret was longer than ten
// characters, and roughly how much longer. A mask whose length tracks the
// thing it hides is not a mask — it is a length oracle.
//
// Keeping the count also keeps the row from reflowing: a revealed secret and
// its mask occupy the same width, so the chip neither grows nor shrinks and
// the buttons beside it stay put.
//
// The first and last few characters stay visible because that is how an
// operator tells one key from another in a list without revealing anything —
// `sk-4ff…` against `sk-fa5…` is enough to recognise the row they want.
export function maskSecret(value: string): string {
  if (!value) return ''
  if (value.length <= 10) return value
  const head = value.slice(0, 6)
  const tail = value.slice(-4)
  const middle = value.length - head.length - tail.length
  return head + '•'.repeat(middle) + tail
}

// A sortable age for a key. An unparseable or missing date becomes 0 so it
// sorts to the bottom of "newest first" instead of the top — an unknown age
// is not the most recent thing.
export function dateValue(k: APIKey): number {
  if (!k.createdAt) return 0
  const t = new Date(k.createdAt).getTime()
  return Number.isNaN(t) ? 0 : t
}

export function isActive(k: APIKey): boolean {
  return k.isActive === 1
}

export function isExpired(k: APIKey): boolean {
  if (!k.expiresAt) return false
  const parsed = new Date(k.expiresAt)
  return !Number.isNaN(parsed.getTime()) && parsed.getTime() < Date.now()
}

// Tokens are shown compactly: a budget is read as a scale ("12.3k of 250k"),
// not as a seven-digit number the eye has to parse.
//
// The billions tier exists because a budget may be written in billions
// ("1.5B"), and reading that back as "1500.0M" would not match the number the
// operator typed.
export function compactTokens(n: number): string {
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(1)}B`
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

// The bounds the edit dialog enforces client-side, matching the server's
// rejections in apikeys_policy.go (issue #2626). A maxLength here keeps the
// operator from typing past the limit the server would refuse; the server
// still rejects an over-long value from a scripted caller.
export const API_KEY_NAME_MAX = 100
export const API_KEY_NOTE_MAX = 500

// The note as the list renders it. A missing or whitespace-only note is the
// empty string, so the row renders no note line rather than a blank one.
export function keyNote(k: APIKey): string {
  return (k.note ?? '').trim()
}

// The save body of the edit dialog: the name and the note, each trimmed the
// way the server trims them. The note is always sent — as the empty string
// when the operator cleared it — because the server reads a missing field as
// "leave the stored value alone", so omitting it would silently keep the old
// note instead of clearing it.
export function keyEditPayload(name: string, note: string): { name: string; note: string } {
  return { name: name.trim(), note: note.trim() }
}

// Status, policy and creation date share one multi-line cell in the table
// rather than three columns: an operator reads them as facts about the same
// key, and the separate columns made the table wider than the row content
// justified.
export function policyBadges(k: APIKey): PolicyBadge[] {
  const badges: PolicyBadge[] = []
  if ((k.rateLimitRpm ?? 0) > 0) badges.push({ label: `${k.rateLimitRpm}/min`, tone: 'info' })
  if ((k.rateLimitRph ?? 0) > 0) {
    badges.push({ label: `${(k.rateLimitRph ?? 0).toLocaleString()}/hour`, tone: 'info' })
  }
  if ((k.rateLimitRpd ?? 0) > 0) {
    badges.push({ label: `${(k.rateLimitRpd ?? 0).toLocaleString()}/day`, tone: 'info' })
  }
  if ((k.rateLimitTpm ?? 0) > 0) {
    badges.push({ label: `${(k.rateLimitTpm ?? 0).toLocaleString()} tok/min`, tone: 'info' })
  }
  if ((k.rateLimitConcurrency ?? 0) > 0) {
    badges.push({ label: `${(k.rateLimitConcurrency ?? 0).toLocaleString()} conc`, tone: 'info' })
  }
  // The spent side travels with the ceiling (#365): a badge naming only the
  // limit leaves an operator unable to tell a key at 2% of its budget from one
  // that is already refusing traffic, and exhausted reads as danger.
  if ((k.tokenQuota ?? 0) > 0) {
    const quota = k.tokenQuota ?? 0
    const used = k.usedTokens ?? 0
    badges.push({
      label: `${compactTokens(used)} / ${compactTokens(quota)} tok`,
      tone: used >= quota ? 'danger' : 'info',
    })
  }
  // The context ceiling is a different axis from the spend ceiling, so it
  // gets its own badge: "128K ctx" cannot be mistaken for a budget.
  if ((k.contextLimit ?? 0) > 0) {
    badges.push({ label: `${compactTokens(k.contextLimit ?? 0)} ctx`, tone: 'info' })
  }
  if ((k.expiresAt ?? '') !== '') {
    badges.push({ label: isExpired(k) ? 'expired' : 'expires', tone: isExpired(k) ? 'danger' : 'info' })
  }
  return badges
}
