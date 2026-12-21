# 3003 — fix(browserlogin): deepseek cookie filter requires the domain dot boundary

The cookie filter kept any Domain whose string ends in `deepseek.com`, so
lookalike-domain cookies (xdeepseek.com, evildeepseek.com) were folded into the
Cookie header replayed to chat.deepseek.com on every request — unrelated sites'
cookies leaked cross-domain for the life of the connection. The filter now
requires the boundary dot: exact `deepseek.com` (after stripping the leading
`.`) or a real subdomain `*.deepseek.com`.

Found in a round-2 origin/main audit (c5a0a6ed1).
