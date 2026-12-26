### Tests

- `TestPatchScalesLinearly` verdicts on the best of 3 interleaved small/large ratio samples, so one scheduler hiccup on a loaded runner no longer reds the `test` job; a quadratic patcher still fails every sample and the test keeps its teeth.
