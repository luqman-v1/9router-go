### proxy

- Kiro token refresh fails soft on network and parse errors (upstream decolua/9router#df51ed77): a dropped packet or a 200 whose body does not parse no longer surfaces as a hard refresh failure. The current access token rides on and the next request refreshes again. HTTP verdicts on the grant (401/403, a 400 carrying invalid_grant) stay hard errors, so the park/re-auth path is unchanged.
