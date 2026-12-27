### Dashboard

- google-ai-plan (Google AI Ultra) sign-in is now wired in the OAuth modal: authorize opens the Google page, the /callback view or the paste field completes via the existing `/api/oauth/google-ai-plan/exchange` (client-held PKCE verifier; follow-up to #2655, behavior per upstream 6845ed994).
