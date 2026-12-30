// OIDC client-secret handling for the SSO settings form (issue #1749).
//
// The server strips `oidcClientSecret` from GET /api/settings responses, so
// the form can never pre-fill it — and a blank field must mean "keep the
// stored secret", not "clear it". The form therefore sends the secret only
// when the operator typed a new value; the backend drops a blank secret the
// same way (see HandleUpdateSettings), so either layer alone preserves it.

/** The settings-payload fragment for a typed OIDC client secret: the secret when non-blank, nothing when blank. */
export function oidcClientSecretUpdate(secret: string): Record<string, string> {
  const value = secret.trim()
  if (value === '') return {}
  return { oidcClientSecret: value }
}
