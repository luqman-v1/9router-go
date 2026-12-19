### fix(chat): route each combo member on its own Messages lane
- A `/v1/messages` combo converts the body once for its first member, so a later multi-lane member (commandcode-goat) received a Chat-shaped body with `role:"tool"` on `/messages` and answered 400. Each member now decides its lane from provider+model and converts the body accordingly.
