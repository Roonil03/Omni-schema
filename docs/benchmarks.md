# Repeatable measurements

Use the Go benchmark commands below for CPU [processor] and allocation comparisons. These are reproducible workloads, not a promise of production capacity. Do not compare a handler benchmark with a remote HTTP measurement as if they measure the same work.

## Handler workloads

`BenchmarkMorphPayloads` covers JSON input to JSON, CBOR, MessagePack, and Avro. String fields have lengths 32, 4,096, and 65,536 bytes. It runs handlers concurrently and includes request construction, parsing, reporting, encoding, and response copying. It excludes the network, authentication middleware, and request rate limiter.

```bash
go test ./cmd/server -run '^$' -bench BenchmarkMorphPayloads -benchmem -count=3 -cpu=1,4,10
```

Go's `-cpu` values set processor parallelism [number of Go threads running simultaneously], not an exact number of active HTTP clients. `RunParallel` varies active workers with this setting. Record the CPU model, OS, Go version, commit, Docker limits, byte size, `ns/op`, `B/op`, and `allocs/op`. See [the benchmark](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/benchmark_test.go).

A local measurement setup uses Windows/amd64, Go 1.27.1, and an Intel Core i9-11900H at 2.50 GHz, without container limits. The short smoke workload uses `-benchtime=100ms -count=1 -cpu=1,4,10`; use the three-repeat command above for comparisons. In PowerShell, quote `'-cpu=1,4,10'` so commas remain part of one argument. Handler throughput from these runs is not a remote request percentile.

## Codec workload

```bash
go test ./internal/codec -run '^$' -bench BenchmarkCBORRoundTrip -benchmem -count=3
```

This measures encoding plus decoding without HTTP. The README's existing badges refer to the separately documented [historical sample](../API_DOCUMENTATION.md#performance-measurements). New workloads do not replace those numbers without running and recording comparable measurements.

## Operators

`GET /metrics` adds `requests_observed_total`, `client_errors_total`, `server_errors_total`, and `registry_errors_total`. `latency_ms.http` measures handled HTTP lifetimes; for WebSockets this is the connection duration, not event delivery latency. The legacy `http_requests_total` remains its instrumented-operation counter for compatibility.

Timing storage holds at most 4,096 samples per stage. Metrics use fixed names and aggregate counters, never request IDs, payloads, schema names, or tenant names as labels. Counts reset on process restart. Dropped queue entries increment `events_dropped_total`. These counters help identify common failures; they do not replace access logs or prove that every event was delivered.
