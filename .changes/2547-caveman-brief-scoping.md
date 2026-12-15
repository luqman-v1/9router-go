### tokensaver: Brief Mode (Caveman) scoping — global / per key / per model

- New `cavemanScopes` settings block: `key:<api key id>` and model ids (with an optional trailing `*` pattern) carry their own `enabled` switch and `level`, each falling back per field to the scope below it.
- The request path resolves Caveman per request — model scope beats key scope beats the global switch — for both the Caveman prompt injection and Caveman input-mode compression.
- Operator behaviour ported from 9router-pro v0.5.104-pro.3 (Caveman terseness scoped global / per API key / per model; model beats key beats global).
