### Executor
- A Claude Messages stream that already delivered `message_stop` now stays a served turn when the client disconnects before upstream EOF. The handler no longer appends an error event or returns `context.Canceled`, so the turn is not recorded as a 499 `client canceled request` and keeps its usage row.
