### feat(runtime): /health answers 503 once the drain has begun

- Once the gateway's shutdown has fired (RequestStop or the fx OnStop), GET /health and /api/health answer 503 {"status":"draining"} so a load balancer stops routing before in-flight requests are cut. An idle gateway keeps answering 200 {"status":"ok"}.
