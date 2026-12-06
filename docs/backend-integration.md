# Backend integration

Run Omni-Schema as an HTTP service beside your backend. Keep a private service address such as `http://omni-schema:8080`; send the token from your backend's secret store. See [networking and storage](containers.md) and the [OpenAPI contract](../openapi.json).

## Convert and inspect

This example sends JSON to CBOR and requests a report [detected changes with field paths]. The response is JSON; its `payload` field contains base64 [text representation of binary data]. Decode it before handing it to a CBOR reader.

```bash
curl --fail-with-body \
  'http://localhost:8080/morph/json/cbor?report=true&strict=true' \
  -H "Authorization: Bearer $OMNI_API_TOKEN" \
  -H 'Content-Type: application/json' \
  --data-binary '{"id":42,"name":"Ada"}'
```

Without `report=true`, the body contains raw target bytes. `strict=true` returns `422` with a JSON report if the service detects loss. A successful strict conversion means no loss was detected by the implemented checks; it is not proof that all schema metadata or external format features survived.

Set connect and response deadlines in your HTTP client. Treat `400`, `409`, `413`, and `422` as requests that need correction. Retry `429` or temporary `503` only after `Retry-After`, with bounded retries. A retry of a conversion repeats computation; event publication is a separate operation and must not be blindly retried. Check response status before saving a body as a binary file.

Register `.proto`, `.capnp`, or supported GraphQL schemas before schema-dependent binary conversions. Store returned version hashes in your deployment records and use the active schema consistently. See [schema operations](../API_DOCUMENTATION.md#2-custom-schema-ingestion). Keep copies for recovery.

## Future Go library

The service can still run with `go run ./cmd/server` or be built from source. Packages under `internal/` cannot be imported by unrelated Go modules. The current module path is `omni-schema`; it is not a stable public import contract.

A future library would need a canonical module path, exported conversion and schema APIs, stable errors, versioned compatibility rules, explicit resource options, and a support policy. That is separate from this service interface. No public library is extracted here.
