### fix(oauth): AutoClaw captcha popup completes after a correct drag

- `runAutoclawCaptcha` resolved its callback promise with `undefined`, which the Aliyun SDK forwards as the biz result — with no result to forward, its result handler never ran and the popup spun in its verifying state after a correct slider drag (#3198). The callback now returns `{captchaResult: true, bizResult: true}` and settling happens from `onBizResultCallback(true)`/`success`, single-shot, with a throwing SDK `destroy()` no longer skipping cleanup. Covered by a unit test that fails on the base commit.
