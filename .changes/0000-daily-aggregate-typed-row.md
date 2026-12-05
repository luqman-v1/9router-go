The daily usage aggregate is now a struct instead of a `map[string]any`.

## User-visible effect

No user-visible change to what is stored. Every counter, bucket and nested block the dashboard reads keeps the same member names and the same values. What changes is how the row is built: a request's daily update used to decode the stored JSON into a nested map, add to it through map reads and map writes, and marshal the map back out — roughly 180 map operations and 184 allocations per request. It now decodes into a struct and adds to its fields, which is the same arithmetic with no map in the way.

## The problem

`writeDailyUsageForUpdate` is among the largest single allocation sites in the request path (7.5MB, ~4.7% of a measured profile), and its marshal runs on **every** request: the memo added earlier amortizes the read away, but the write is still per request, and the read still happens once per memo window.

On a realistic row (5,000 requests, four buckets, one provider), the round-trip measured:

| | before | after |
|---|---|---|
| parse (read side) | 8,326 B/op, 122 allocs | 8,271 B/op, 30 allocs |
| marshal (write side) | 1,770 B/op, 62 allocs | 1,800 B/op, 13 allocs |

The bytes are flat — the row's JSON is the same size either way — and the **allocation count drops ~78% on both halves**. That is the point: fewer allocations per request means less for the collector to trace and sweep, which is the pressure this campaign has been removing.

It also removes the reason the three JSON helpers existed. The map form had to read a value as either `float64` (what a parse produces) or `int` (what an increment wrote back), and a reader that only accepted one of them froze every counter at its first increment. A struct has one type per field, so that whole class of bug is gone, and the three helpers plus their tests are deleted rather than left behind.

## The shape, and how it is protected

The stored row's shape is the contract, because the dashboard reads it. Three tests pin it, and they all run against a real SQLite file:

- `TestDailyUsageRowKeepsTheStoredShape` drives the aggregate the way the request path does (three successes and a failure through one connection) and asserts every member of every bucket. It was written **before** the change and captured from the old implementation, which caught three things the implementation actually does that a reasonable reader would not guess: the error path adds no cost, the error path writes only `byProvider` and `byModel` (so the other buckets stay at the successful request count), and `maskAPIKey` masks the middle of a key.
- `TestDailyUsageRowColdStartStartsEmpty` pins a first request on an empty day: exactly one request's worth of every counter, and no `errors` member on a success-only day.
- `TestDailyUsageRowSurvivesAReparse` pins the memo's round-trip: a row written, read back from the database, and merged again must accumulate rather than reset.

Two details worth knowing before touching this row again: json/v2's `omitempty` does **not** drop a zero `int` (only a zero string), so the optional members here are the string labels, and `errors` carries `omitzero`; and the member *order* changes, which nothing reads — the dashboard reads by name, and json/v2 sorts map members either way.

The daily aggregate's benchmarks under `-race` and the whole suite pass unchanged.
