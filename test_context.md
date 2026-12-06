# Local test guide

Use this guide to design regression tests for Omni-Schema. The public contract is the [API reference](./API_DOCUMENTATION.md) and [OpenAPI document](./openapi.json). Read the implementation and relevant format restrictions before deciding what a test should expect.

## Start from the checkout

Production code uses Go 1.25 and the standard library. Keep tests, fixtures and generated outputs local: `*_test.go`, `tests/`, `testing_files/` and `scripts/container-smoke.ps1` are ignored. A fresh clone does not contain the historical test suite. Do not force-add ignored tests or overwrite another contributor's tests.

To use the historical suite as a starting point, list the files at [the last tracked test revision](https://github.com/Roonil03/Omni-schema/tree/63954155e8603384207da36e72c9209a36fabc13):

```sh
git ls-tree -r --name-only 63954155e8603384207da36e72c9209a36fabc13
```

For example, restore the historical HTTP matrix only if its local file is absent. This changes the working copy, not the index. A shallow clone may need to fetch the revision first (`git fetch --unshallow origin`).

```sh
if [ ! -e cmd/server/morph_matrix_test.go ]; then
  git restore --source=63954155e8603384207da36e72c9209a36fabc13 --worktree -- cmd/server/morph_matrix_test.go
fi
go test -v ./cmd/server -run '^TestHTTPMorphMatrix$' -count=1
```

In PowerShell:

```powershell
if (-not (Test-Path cmd/server/morph_matrix_test.go)) {
    git restore --source=63954155e8603384207da36e72c9209a36fabc13 --worktree -- cmd/server/morph_matrix_test.go
}
go test -v ./cmd/server -run '^TestHTTPMorphMatrix$' -count=1
```

Restore only the missing test files and fixtures needed for a check. Some historical tests share helpers in other test files, including `canonical()` in `internal/codec/matrix_test.go` and `reportTestServer()` in `cmd/server/report_test.go`. Read the selected tests and adapt them to the current implementation. Alternatively, create a new self-contained test as shown below. Verify that the named test actually ran and passed: `go test` can exit successfully with `[no test files]` or `[no tests to run]`.

## Test at the appropriate layer

- [Lexer](./internal/lexer), [lowering](./internal/lower) and [UIR](./internal/uir): parse supported schema syntax, find named types, project fields and check `Node.Type`, `Value`, `Presence`, `TypeExpr` and ordered list elements. Cover absent versus explicit null, required versus optional fields, defaults, name matching, numeric conversions and nested objects/lists.
- [Codec](./internal/codec): call `codec.DecodePayload(source, raw, codec.Options{})` and `codec.EncodePayload(target, node, opts)`. For schema-aware decoding and encoding, supply `Options{Schema: root, TypeName: "User", RequireType: true}`. Decode the result and compare it with independently defined expected values.
- [HTTP](./cmd/server/main.go): use tests in package `main` with `newMux()`, `httptest.NewRecorder` and `httptest.NewRequest`. This exercises routing and middleware as well as the handler. Use `httptest.NewServer` for actual HTTP connections and WebSocket upgrades.
- [Registry](./internal/registry): use `registry.NewRegistry()` for in-memory tests or a separate snapshot in `t.TempDir()` for storage tests. Check the persisted and reconstructed state, not just an HTTP success response.
- [Streaming](./internal/stream) and [WebSocket networking](./internal/network): test broker selection and emitted frames directly, then use a local HTTP test server to check the upgrade and subscription lifecycle.

## Plan each test case

Use this template for a test or subtest:

- **Contract:** the behavior and the documentation or implementation defining it.
- **Setup and input:** the minimal fixture, configuration and initial state.
- **Action:** the request, call or event to perform.
- **Expected result:** independently specified values, types, response shape or error.
- **Side effects and cleanup:** observable state changes (or their absence), resources to close and settings to restore.

For example, to reject an unknown target format:

- Contract: the [HTTP error contract](./API_DOCUMENTATION.md#4-http-status-codes--error-handling) requires `400` for an unknown target identifier.
- Setup and input: a fresh mux with local authentication disabled, JSON body `{"a":1}`, `Content-Type: application/json` and request ID `local-unknown-target`.
- Action: `POST /morph/json/not-a-format`.
- Expected result: status `400`, plain-text body `unsupported target format: not-a-format\n`, and the same `X-Request-ID` in the response.
- Side effects and cleanup: no conversion attachment or successful payload; restore test configuration with `t.Setenv` and do not modify the registry.

## Fixtures and expected results

Start with `{"name":"Ada","id":42,"ok":true}` for the shared flat-record subset. Use `syntax="proto3"; message User { string name=1; int32 id=2; bool ok=3; }` with real field tags for Protobuf tests. For binary fixtures, use independently specified bytes, such as CBOR `a1616101` for `{"a":1}`, or fixtures from an independent reader/writer. Do not rely only on encoding and decoding with the same implementation to establish correctness.

Add variations covering Unicode, empty strings and bytes, empty objects and arrays, explicit null and missing keys, booleans, zero and negative numbers, signed and unsigned 64-bit endpoints, values above 2^53, float widths and nonfinite values where supported, homogeneous multi-record arrays and nested collections. For fixed schemas, add a renamed or unknown field, a missing required field and ambiguous named types. Keep malformed-input cases small and deterministic. Assert errors for input outside the supported subset.

Compare exact return values and types, list order, and relevant metadata. Use `json.Decoder.UseNumber()` or typed fields to check large JSON integers without converting them to `float64`. Use `bytes.Equal` for binary fields; compare decoded object fields rather than raw object ordering unless deterministic bytes are explicitly part of the contract. Do not compare full UIR trees blindly because parent links and irrelevant metadata can differ. Check the documented shape before comparing fields, and do not accept an empty result as a pass.

## Conversion coverage

The [advertised format list](./internal/codec/formats.go) has ten entries: JSON, MessagePack, Protobuf, GraphQL, Avro, OData, Cap'n Proto, Parquet, HDF5 and CBOR. Exercise all 100 ordered source/target pairs, including same-format pairs, with the flat fixture. Keep separate subtests for the source and target names and cover aliases, raw bodies, multipart file and text fields, format precedence and filename detection. The historical [codec matrix](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/internal/codec/matrix_test.go) and [HTTP matrix](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/morph_matrix_test.go) are useful smoke checks, but more specific fidelity assertions are still needed:

- GraphQL HTTP output is SDL, not result data. Parse its schema and assert type/field definitions. For data round trips at the codec layer, use GraphQL result JSON; for subscription output, assert selected result values.
- Protobuf and Cap'n Proto need real schemas for faithful names and types. Test with registered source and target schemas, using distinct source/target type selectors where applicable. Do not treat generic schema-free conversion as a fidelity check. Cap'n Proto supports the single-segment struct subset.
- Avro, Parquet and HDF5 support restricted flat row shapes. Test multiple rows, missing values, field order and documented one-row shape changes. Avro uses uncompressed OCF. Parquet and HDF5 are Omni-specific layouts, not interoperable standard files, despite recognizable signatures.
- CBOR accepts definite lengths, text keys and supported scalar/container values. Check byte strings separately from text; JSON/OData use base64 for bytes and cannot represent nonfinite numbers. Review the [CBOR target restrictions](./API_DOCUMENTATION.md#cbor-limits) before expecting another codec to accept native CBOR values.
- OData is a supported JSON envelope subset, not a query engine. Check metadata and the `value` payload independently.

For interoperability, use the [historical independent fixtures and runner](https://github.com/Roonil03/Omni-schema/tree/63954155e8603384207da36e72c9209a36fabc13/tests/interop). Restore the missing supporting files as well as the Go test before running its documented command. Its Protobuf and Avro checks use independent libraries in both directions for the documented subset; its Parquet and HDF5 checks expect independent readers to reject Omni files and Omni to reject standard fixtures. Do not claim conformance from a round trip, magic bytes or an HTTP status alone. See [conversion fidelity and detection](./docs/conversions.md).

## HTTP, reports and strict mode

Create a new file `cmd/server/local_cbor_example_test.go` (choose a different name if that path or test name already exists). This self-contained test requires no restored fixtures or helper tests:

```go
package main

import (
    "bytes"
    "net/http"
    "net/http/httptest"
    "strings"
    "testing"
)

func TestLocalCBOROutput(t *testing.T) {
    t.Setenv("OMNI_ENV", "")
    t.Setenv("OMNI_API_TOKEN", "")
    t.Setenv("OMNI_TENANT_TOKENS", "")
    t.Setenv("OMNI_TRUSTED_PROXIES", "")
    req := httptest.NewRequest(http.MethodPost, "/morph/json/cbor?strict=true",
        strings.NewReader(`{"a":1}`))
    req.Header.Set("Content-Type", "application/json")
    req.Header.Set("X-Request-ID", "local-cbor")
    w := httptest.NewRecorder()
    newMux().ServeHTTP(w, req)

    want := []byte{0xa1, 0x61, 'a', 0x01}
    if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), want) {
        t.Fatalf("status=%d body=%x, want 200 %x", w.Code, w.Body.Bytes(), want)
    }
    if w.Header().Get("Content-Type") != "application/cbor" ||
        w.Header().Get("X-Conversion-Kind") != "lossless" ||
        w.Header().Get("X-Request-ID") != "local-cbor" {
        t.Fatalf("unexpected headers: %v", w.Header())
    }
}
```

```sh
gofmt -w cmd/server/local_cbor_example_test.go
go test -v ./cmd/server -run '^TestLocalCBOROutput$' -count=1
```

Extend with default raw bytes and `report=true`. For the raw response, assert `Content-Type`, `Content-Disposition` (parse its filename with `mime.ParseMediaType`), `Content-Length`, `X-Conversion-Kind` and `X-Request-ID`. For the JSON report response, assert the envelope fields `format`, `filename`, `contentType`, `encoding`, `payload` and `report`, decode the base64 `payload`, and compare it with the independently expected bytes and the raw response. The report envelope describes the converted payload; it is not returned as an attachment. For known loss, such as a dropped projected field, inspect `report.lossy`, `kind`, field `path` and `category`; assert that `strict=true` rejects detected loss with `422`, while a safe coercion succeeds. Check the 1,024-entry report bound and `omitted` count when relevant. Descriptions should not disclose original field values. Reporting is a preflight assessment, not proof of lossless conversion.

Cover missing and ambiguous schemas/types, missing and malformed input, unknown formats and malformed option values. Assert the documented status and response shape for each route, including plain-text errors versus JSON reports, and verify no successful output is returned on failure. See the [error contract](./API_DOCUMENTATION.md#4-http-status-codes--error-handling) and [historical report tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/report_test.go).

## Registry, authorization and subscriptions

- Register two versions of a named schema using multipart files; capture the returned version hashes instead of hardcoding them. Compare `list`, active lookup, `diff`, activation/deprecation and re-registration behavior. Test equivalent JSON key ordering, historical-version reuse and the backward/forward/full compatibility policies against every retained version, including deprecated ones. Expect `409` on incompatible registration under the configured policy and no state change. For persistence, reopen a registry from its temporary file, compare every stored version and active/deprecated flag, and check readiness and unchanged state on storage errors. See [registry storage tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/internal/registry/storage_test.go) and [registry contract](./docs/registry.md).
- Use synthetic administrator and two tenant credentials in an isolated test. Verify authorization and namespace isolation throughout registration, listing, lifecycle operations, diff, conversion, subscription and event publication. Check production-mode behavior with missing/invalid credentials, unauthenticated monitoring routes, and the documented trusted-proxy, quota and concurrency policies. See [authorization tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/security_test.go) and [security configuration](./docs/security.md).
- Use `subscription { transactionUpdated { id name } }` with `type Transaction { id: ID! name: String! } type Subscription { transactionUpdated: Transaction }` as a schema-bound fixture. Publish an event with an extra field and verify selected data, aliases, operation-name selection, fragments and errors for invalid selections. For non-GraphQL targets with the schema bound, set `targetType=Transaction`; without a schema there is no selection filtering. Verify distinct tenants receive their own events and the bound schema version remains stable across activation. Test bounded deduplication within a subscription: repeated nonempty event IDs are suppressed while remembered, but the set is cleared on insertion of a new ID after it exceeds 4,096 entries, and empty IDs are not deduplicated. See [subscription state](./internal/stream/subscription.go). Test completion and cleanup.
- Exercise all advertised stream targets: JSON, OData and GraphQL use text `next` envelopes; binary targets use `OMNI`, version 1, a two-byte big-endian header length, a JSON header and raw payload. Read with `stream.DecodeBinaryEnvelope` and decode the payload with target-specific schema options, then compare actual values and event metadata. Containers default to batches of 16; set `batchSize=1` for immediate single-event output. Test full batch delivery and the absence of timer-based partial flush. Delivery is best effort, with no replay or resume guarantee. See the [stream matrix](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/internal/stream/matrix_test.go), [WebSocket tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/internal/network/websocket_test.go) and [subscription contract](./API_DOCUMENTATION.md#subscription-requests).

## Resource bounds and test isolation

Test documented limits at the boundary and just beyond using bounded fixtures. Conversion and schema upload bodies have a 10 MiB limit, schema text has a 1 MiB limit, and events and WebSocket messages have a 5 MiB limit. Binary decoders use depth 64, 100,000 work units and 16 MiB copied data; CBOR has depth 64 and 100,000 items including keys. Projection uses depth 128, 100,000 work units and 8,192-byte field paths. Container batch sizes range from 1 to 64, with 32 subscriptions per connection. Check expected errors and cleanup, not just completion without a panic. The [resource limits](./docs/security.md#resource-limits) and [format budgets](./docs/conversions.md#resource-bounds-and-fuzz-targets) describe the remaining restrictions.

Use fresh mux, registry and broker instances where appropriate. HTTP tests that replace `registry.Default` or `stream.DefaultBroker` should save the old reference and restore it with `t.Cleanup` after closing connections. Do not use `t.Parallel` with mutable package globals or `t.Setenv`. Set relevant configuration explicitly, use `t.TempDir()` for persistent registry files, and never write to a live `registry_store.json`. Use deadlines on socket reads, close bodies and connections, and synchronize event delivery instead of relying on long sleeps. For cumulative metrics, compare deltas rather than process-wide absolute totals. A mux has its own 120-request-per-minute limiter; do not share one across unrelated large HTTP test cases.

## Run and report checks

From the repository root, format the new tests, run their named cases with `-v -count=1`, then run the complete locally available checks:

```sh
go test -v -count=1 ./...
go test -race ./...
go vet ./...
git diff --check
```

Use `go test ./internal/codec -run '^$' -fuzz FuzzCBOR -fuzztime=15s` for a short parser fuzz check after restoring its test and helper files. The [conversion guide](./docs/conversions.md#resource-bounds-and-fuzz-targets) lists other fuzz targets. Run Compose and the opt-in `TestComposeMorphMatrix` only against a fresh, isolated local server; the test uses 110 requests including readiness. See [running checks](./CONTRIBUTING.md#run-checks) and the [container guide](./docs/containers.md) for setup. Keep development event injection disabled except during isolated local subscription checks. Never exercise production deployments or credentials as part of routine tests.

Record test names, fixture conditions, exact commands, expected and observed results, and any omitted coverage in the pull request. Show that a regression fails before the fix and passes afterward when practical. Report skipped, missing and unrun tests separately from passing ones. A smoke check, short fuzz run or internal conversion matrix does not establish comprehensive fidelity, standard conformance or unrestricted resource safety.
