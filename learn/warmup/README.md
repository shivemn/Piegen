# Go warm-up

A practice service, kept out of the product code. It asks several fake merchants for a price at the same time and returns the cheapest offer that arrives before a deadline.

```
go run ./cmd/warmup
curl "localhost:8081/quote?item=rice"
go test -race ./...
```

## What to read in it, in order

| File | Go idea | Where Piegen uses it |
| --- | --- | --- |
| `merchant.go` | `select` on a timer vs `ctx.Done()` | Every call to Redis, Postgres and the rail respects a deadline |
| `quote.go` | One goroutine per call, a buffered channel, no leaks | Fan-out to stores; draining the outbox |
| `quote.go` | Sentinel errors, a custom error type, `%w`, `errors.Is` / `errors.As` | Deny reasons and rail errors |
| `server.go` | Go 1.22 method routing (`GET /quote`), per-request timeouts | The gateway's HTTP API |
| `cmd/warmup/main.go` | `signal.NotifyContext` and graceful shutdown | Never drop a decided payment on restart |
| `*_test.go` | Table-driven tests, `httptest`, the race detector | Every package |

## Try these changes

1. Return as soon as the first offer arrives, and cancel the rest (hint: a derived context and `cancel()`).
2. Add a third failure kind, `ErrClosed`, and map it to `"closed"` in the response.
3. After change 1, remove the buffer from the `replies` channel. The merchants you stopped listening to now block forever on send. Prove it with `runtime.NumGoroutine()` in a test, then put the buffer back.
