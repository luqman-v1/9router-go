const SUFFIX_RE = /\(([^()]*)\)$/
const LEVELS = new Set(['off', 'none', 'auto', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'])
const TIERS = new Set(['fast', 'priority', 'standard', 'default'])

interface Suffix {
  base: string
  level: string
  tier: string
  safe: boolean
}

function suffix(model: string): Suffix {
  const match = model.match(SUFFIX_RE)
  if (!match) return { base: model, level: '', tier: '', safe: true }
  const parts = match[1].split(',').map((part) => part.trim())
  const tiers = parts.filter((part) => TIERS.has(part.toLowerCase()))
  const levels = parts.map((part) => part.toLowerCase()).filter((part) => LEVELS.has(part))
  const safe = parts.length === tiers.length + levels.length && tiers.length <= 1 && levels.length <= 1
  return {
    base: model.slice(0, match.index),
    level: levels[0] === 'none' ? 'off' : (levels[0] ?? ''),
    tier: tiers[0] ?? '',
    safe,
  }
}

export function parseComboModelThinking(model: string): { base: string; level: string } {
  const parsed = suffix(model)
  return { base: parsed.base, level: parsed.level }
}

export function canEditComboThinking(model: string): boolean {
  return suffix(model).safe
}

export function hasComboModelTier(model: string): boolean {
  return suffix(model).tier !== ''
}

export function comboThinkingLevels(levels: string[] | undefined): string[] {
  if (!Array.isArray(levels)) return []
  return [...new Set(levels.filter((level) => LEVELS.has(level) && level !== 'auto').map((level) => level === 'none' ? 'off' : level))]
}

export function applyComboModelThinking(model: string, level: string): string {
  const parsed = suffix(model)
  if (!parsed.safe) return model
  const clean = level.trim().toLowerCase()
  if (clean && clean !== 'auto' && !LEVELS.has(clean)) return model
  const parts = [parsed.tier, clean].filter(Boolean)
  return parts.length ? `${parsed.base}(${parts.join(',')})` : parsed.base
}
