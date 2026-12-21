### fix(chat): count `fallbacks_total{reason=unhealthy}` on real unhealthy skips only

- The `unhealthy` fallback reason sat after the health gate in `handleAccountFallback` instead of inside it, so the gate's unhealthy branch returned before the counter fired while every ordinary no-pin dispatch that passed the health check incremented the reason. The increment now lives in the unhealthy branch before its return: refused dispatches are counted, healthy traffic is not (#2960).
