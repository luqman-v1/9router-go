### ux(web): refused combo policy saves now roll back and toast

- Every `comboStrategies` policy write in CombosView goes through one optimistic-patch helper (`optimisticPatch` in `combos/types.ts`, wrapped as `patchComboStrategies`): the card updates at once, and a refused `patchSettings` rolls the card back to the previous value and raises a `notifications.error` toast — previously seven handlers only logged to the console and the operator believed the save had landed (#2948).
- The bulk strategy apply gains the same rollback it was missing, and the two blocking `alert()` sites (partial bulk delete, bulk strategy failure) become toast notifications.
