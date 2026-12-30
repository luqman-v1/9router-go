import type { ModelRouteCheck } from '../api/types'

/** Built-in Claude Code aliases the CLI expands itself before calling the gateway. */
export const CLAUDE_CODE_MODEL_ALIASES = ['sonnet', 'opus', 'haiku'] as const

/**
 * Claude Code accepts its own aliases in every model field, optionally with a
 * [1m] context suffix or a trailing "(level)" thinking suffix. Those never
 * reach the gateway verbatim, so a route verdict for them would be noise.
 */
export function isClaudeCodeModelAlias(toolId: string, value: string): boolean {
  if (toolId !== 'claude') return false
  const base = value
    .trim()
    .replace(/\([^()]*\)$/, '')
    .replace(/\[1m\]$/i, '')
    .trim()
    .toLowerCase()
  return (CLAUDE_CODE_MODEL_ALIASES as readonly string[]).includes(base)
}

/** Reason shown under a CLI tool model field whose route verdict is not routable. */
export function modelRouteWarning(check: ModelRouteCheck | null | undefined): string {
  if (!check || check.routable) return ''
  const provider = (check.provider || '').trim()
  if (check.reason === 'no_active_connection') {
    if (provider) {
      return `Provider "${provider}" has no active connection. Pick a model from the list, or connect ${provider} in Providers.`
    }
    return 'No active provider can serve this model. Pick a model from the list, or connect a provider in Providers.'
  }
  return 'The gateway does not recognize this model ID. Pick one from the list, or check the provider prefix.'
}
