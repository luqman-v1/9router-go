export type JailbreakPosition = '' | 'system' | 'append'
export type JailbreakMode = '' | 'chat'

export function coerceJailbreakMode(mode: string | undefined): JailbreakMode {
  return mode === 'chat' ? 'chat' : ''
}

export function coerceJailbreakPosition(
  position: string | undefined,
  mode: string | undefined,
): JailbreakPosition {
  if (position === 'system') return 'system'
  if (position === 'append' && coerceJailbreakMode(mode) !== 'chat') return 'append'
  return ''
}

export function selectJailbreakMode(
  mode: string | undefined,
  currentPosition: string | undefined,
): { mode: JailbreakMode; position: JailbreakPosition } {
  const nextMode = coerceJailbreakMode(mode)
  return {
    mode: nextMode,
    position: coerceJailbreakPosition(currentPosition, nextMode),
  }
}
