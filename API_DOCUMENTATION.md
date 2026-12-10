# API reference

Omni-Schema receives data, maps it to a selected schema [field names and types] when requested, and returns the target bytes. The sections below describe the [server implementation](./cmd/server/main.go).

## Endpoint index

Each checkmark links to the endpoint's inputs, output, and limits.

| Method | Endpoint | Purpose | Details |
| :--- | :--- | :--- | :---: |
| POST | `/morph/{source}/{target}` | Convert a file or request body | [✓](#conversion-requests) |
| POST | `/morph` or `/morph/{target}` | Convert using query or form fields | [✓](#conversion-requests) |
| POST | `/system/schema` | Register a schema version | [✓](#register-a-schema) |
| GET | `/system/schema?name=` | List versions of a named schema | [✓](#list-schema-versions) |
| POST | `/system/schema/activate` | Select an active version | [✓](#activate-a-version) |
| POST | `/system/schema/deprecate` | Mark a version deprecated | [✓](#deprecate-a-version) |
| GET | `/system/schema/diff` | Compare two versions | [✓](#compare-versions) |
| GET | `/graphql/subscriptions` | Upgrade to a live event connection | [✓](#subscription-requests) |
| POST | `/dev/events` | Publish a development event | [✓](#event-injection) |
| GET | `/healthz` | Get server status and metrics | [✓](#health) |
| GET | `/readyz` | Check registry initialization | [✓](#readiness) |
| GET | `/metrics` | Get counters and timing measurements | [✓](#metrics) |

The server enforces the listed methods and returns `405` with `Allow` for a mismatch. JSON operation responses use `application/json`. The machine-readable [OpenAPI contract](./openapi.json) covers HTTP requests, authentication, outputs, errors, and headers. WebSocket message details are described below.

[Formats](#formats) · [Conversion flow](#how-conversion-works) · [Authentication](#authentication-and-client-identity) · [Errors](#4-http-status-codes--error-handling) · [Configuration](#configuration) · [Performance](#performance-measurements)

## Base URLs

Use `http://localhost:8080` for the default local server. [https://morph-gateway.onrender.com](https://morph-gateway.onrender.com) is the historical hosted address. Confirm the current base URL, token, and enabled formats with the deployment owner before use. Hosted commands in the [README](./README.md#use-the-render-api) and [examples](./examples/README.md#call-the-hosted-deployment) use `OMNI_BASE_URL` for that confirmed URL.

Commands here use Bash, a running local server, and no token. For a protected server, add `-H "Authorization: Bearer $OMNI_API_TOKEN"`. In PowerShell, use `curl.exe`, join continued commands onto one line, and use `$env:OMNI_API_TOKEN`.

## Authentication and client identity

Set `OMNI_ENV=production` and `OMNI_API_TOKEN` to protect conversion, schema operations, subscriptions, and event injection. Send a configured token as `Authorization: Bearer <token>` or `X-API-Token: <token>`. The shared token is an administrator credential. Optional `OMNI_TENANT_TOKENS` maps tenant names to distinct scoped tokens. Production without an accepted token returns `401`. Health, readiness, and metrics remain unauthenticated for private-network monitoring. See [deployment security](./docs/security.md).

The rate limit [maximum requests in a time window] is 120 requests per minute per client key, across all routes. The key combines the client address and authenticated administrator or tenant identity. Invalid tokens share the anonymous quota. Forwarded addresses are ignored unless the socket peer is in `OMNI_TRUSTED_PROXIES`. The trusted chain is walked from right to left until an untrusted address is reached. A rejected request returns `429` and `Retry-After` seconds. See [proxy configuration and resource bounds](./docs/security.md).

With scoped credentials, schema names are prefixed by the authenticated tenant [group with its own schemas]. Explicit other-tenant names or headers are rejected. `X-Tenant-ID` or `tenant` lets administrators select a namespace; those names alone never grant authorization. All schema operations apply the same scope. See [tenant authorization](./docs/security.md#credentials-and-tenants).

`X-Request-ID` is echoed on responses, or generated when absent. Treat it as a request label, not an authentication value.

## Formats

The links in the name column lead to official format documentation. Checkmarks link to this project's conversion and streaming behavior. Sources and targets use the identifiers below; aliases are case-insensitive. See [format normalization](./internal/codec/formats.go) and [output headers](./cmd/server/main.go).

| Format | Identifier and aliases | Output file | Content type | Convert | Stream |
| :--- | :--- | :--- | :--- | :---: | :---: |
| [JSON](https://www.json.org/json-en.html) | `json` | `.json` | `application/json` | [✓](#format-limits) | [✓](#event-output) |
| [MessagePack](https://msgpack.org/) | `msgpack`, `messagepack`, `msgpck` | `.msgpack` | `application/msgpack` | [✓](#format-limits) | [✓](#event-output) |
| [CBOR](https://www.rfc-editor.org/rfc/rfc8949.html) | `cbor` | `.cbor` | `application/cbor` | [✓](#cbor-limits) | [✓](#event-output) |
| [Protobuf](https://protobuf.dev/) | `protobuf`, `proto`, `pb` | `.pb` | `application/protobuf` | [✓](#schema-selection) | [✓](#event-output) |
| [Cap'n Proto](https://capnproto.org/) | `capnproto`, `capnp` | `.capnp` | `application/capnproto` | [✓](#schema-selection) | [✓](#event-output) |
| [GraphQL](https://graphql.org/) | `graphql`, `gql` | `.graphql` | `application/graphql` | [✓](#format-limits) | [✓](#event-output) |
| [Avro](https://avro.apache.org/) | `avro` | `.avro` | `application/avro` | [✓](#format-limits) | [✓](#event-output) |
| [OData](https://www.odata.org/) | `odata` | `.json` | `application/json` | [✓](#format-limits) | [✓](#event-output) |
| [Parquet](https://parquet.apache.org/) | `parquet`, `pq` | `.parquet` | `application/parquet` | [✓](#format-limits) | [✓](#event-output) |
| [HDF5](https://www.hdfgroup.org/solutions/hdf5/) | `hdf5`, `h5`, `hdf` | `.h5` | `application/x-hdf5` | [✓](#format-limits) | [✓](#event-output) |

### Complete conversion matrix (100 pairwise routes)

All ten advertised identifiers can be used as both source and target. This gives 100 ordered routes, including same-format conversions. The [HTTP matrix](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/morph_matrix_test.go) exercises a common fixture on every route. A checkmark means the route exists, not that all values or external files work.

### Format limits

JSON and MessagePack carry supported scalar [single value], object, and array types. JSON integer input preserves signed and unsigned 64-bit values; larger integers and floating-point overflow or nonzero underflow return `400`. JSON cannot carry NaN [a special value meaning not a number] or Infinity. See [JSON parsing](./internal/lexer/json.go) and [MessagePack](./internal/codec/msgpack.go).

Protobuf and Cap'n Proto require a registered schema for faithful field names and types. Without one, generic mappings cannot recover the original names and types. The Cap'n Proto implementation supports single-segment structs, text, and lists. See [Protobuf](./internal/codec/protobuf.go) and [Cap'n Proto](./internal/codec/capnproto.go).

HTTP GraphQL output is SDL [text that defines GraphQL types]. It is a schema description, not a data round trip. The GraphQL decoder accepts result JSON or supported SDL through [ParseGraphQL](./internal/codec/graphql.go). Schema-bound subscriptions using the `graphql` target produce selected result data. The project does not implement a full GraphQL query execution engine.

Avro uses OCF [Avro's file container] with the null codec [uncompressed file blocks]. Independent Protobuf and Avro checks cover the documented subset in both directions. The current Parquet and HDF5 bytes are Omni-specific representations; independent readers reject them. Their standard signatures do not make them interoperable standard files. See [independent tests and feature limits](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/tests/interop/README.md) before choosing a file format for an external application.

OData supports JSON response objects containing `@odata.context`, `@odata.type`, and `value`, with supported EDM [OData's data type model] annotations. It does not execute `$filter`, `$expand`, or other OData queries. See [OData](./internal/codec/odata.go).

### CBOR limits

The [CBOR implementation](./internal/codec/cbor.go) accepts objects with text keys, arrays, UTF-8 strings, bytes, 64-bit integers, floating-point values, booleans, and null. It accepts declared lengths only. It rejects tags [extra type labels], arbitrary map keys, duplicate keys, trailing bytes, more than 64 nesting levels, and more than 100,000 items including map keys.

The [target validation](./internal/codec/cbor_target.go) rejects unsupported CBOR combinations with `400`:

- JSON and OData encode bytes as base64 [text representation of binary data]. They reject NaN and Infinity.
- Protobuf and Cap'n Proto reject explicit null. Cap'n Proto requires an object.
- Avro, Parquet, and HDF5 accept flat records or arrays of records with matching fields and types. They reject nested containers and unsigned integers above `MaxInt64`. A single object may decode as a one-record array.
- Parquet and HDF5 reject explicit null fields. Parquet also rejects native bytes.
- GraphQL schema output requires an object, nonempty object types, and valid GraphQL field names.

## How conversion works

The [conversion handler](./cmd/server/main.go) follows these steps:

1. Read a file or request body and resolve source and target identifiers.
2. Load the active source and target schemas, if requested.
3. Decode the source into UIR [shared in-memory data representation].
4. If a target schema is supplied, select its type and project [map data fields to schema fields] the data. Unknown fields are ignored. Missing fields may become null, except for Protobuf and Cap'n Proto output.
5. Check supported target values, then encode the result. The HTTP GraphQL target generates SDL.
6. Return target bytes with a filename, content type, and conversion report header.

See [decoder registration](./internal/codec/registry.go), [schema type selection](./internal/uir/schema.go), [projection](./internal/uir/project.go), and [format options](./internal/codec/options.go).

## 1. Payload & schema morphing

### Conversion requests

`POST /morph/{source}/{target}` takes explicit format names. `POST /morph/{target}` takes the source from query, form, or uploaded filename. `POST /morph` takes both from query or form. Precedence is path, then query, then form; source detection from the uploaded extension is the final fallback. A raw request needs an explicit source. See [routing](./cmd/server/main.go).

Create `data.json` with `{"id":42,"name":"Ada","active":true}`, then upload it:

```bash
curl --fail-with-body -OJ http://localhost:8080/morph/json/msgpack \
  -F "file=@data.json"

curl --fail-with-body -OJ http://localhost:8080/morph \
  -F "file=@data.json" -F "target=cbor"
```

The first command saves `data.msgpack`; the second saves `data.cbor`. Do not set a multipart [request containing separate named fields] content type manually; curl supplies the boundary [separator between uploaded fields].

For raw binary input, use `--data-binary` to keep bytes unchanged:

```bash
curl --fail-with-body "http://localhost:8080/morph?source=cbor&target=json" \
  -H "Content-Type: application/cbor" --data-binary @data.cbor \
  -o roundtrip.json
```

Multipart requests accept `file`, or a text `payload` field with `data` as a fallback. The request body limit is 10 MiB, including multipart overhead. Missing data and malformed uploads return `400`. See [request reading](./cmd/server/main.go).

### Schema selection

All schema and type selectors are query parameters:

| Parameter | Use |
| :--- | :--- |
| `sourceSchema` | Active schema for source decoding |
| `sourceType` | Named type in the source schema for decoding |
| `targetSchema` | Active schema for field mapping and encoding |
| `targetType` | Named type in the target schema for field mapping and encoding |
| `schema` | Fallback for both schema selectors |
| `type` | Fallback for both type selectors |

For HTTP conversion, `sourceType` and `targetType` select types independently; `type=User` supplies `User` for either selector that is absent. An explicitly named missing schema returns `404`. Explicit type names are checked only when the corresponding source or target schema is present; a name absent from that schema returns `400`. Schema-aware Protobuf and Cap'n Proto decoding reject an ambiguous source schema with `400`. Target projection also resolves the payload type and returns `400` for ambiguity. Select `sourceType` or `targetType` for a schema with several candidates. Unknown input fields can be dropped. An empty encoded result returns `400`. Selected output fields are returned directly without an extra root wrapper. See [type resolution](./internal/uir/schema.go) and [HTTP schema tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/cbor_variations_test.go).

### Conversion output

Success is `200` with raw bytes by default. The opt-in `report=true` parameter returns a JSON envelope [object wrapping the bytes and report] instead:

| Header | Returned value |
| :--- | :--- |
| `Content-Type` | Target content type from the format table |
| `Content-Disposition` | `attachment; filename="basename.ext"` |
| `Content-Length` | Byte length of the output |
| `X-Request-ID` | Supplied or generated request label |
| `X-Conversion-Kind` | `lossless`, `safe_coercion`, or `lossy` |

Uploads keep the filename base. Raw requests use `converted.ext`. The conversion-kind header reflects detected projection and target-format changes; it does not certify compatibility or full value preservation. See [conversion reporting](./docs/conversions.md).

### Reports and strict mode

Add `?report=true` for JSON containing `format`, `contentType`, `filename`, `encoding: "base64"`, `payload`, and `report`. Decode the base64 payload before reading the target bytes. The report includes `kind`, `lossy`, and up to 1,024 entries with `path`, `kind`, `category`, and `detail`. `omitted` counts entries beyond the limit; loss detection still affects the overall classification.

Add `?strict=true` to reject detected loss with `422` and a JSON body containing `error` and `report`. This works with raw downloads or report envelopes. Known field drops, precision loss, shape changes, and unsupported metadata can trigger rejection. Safe coercions [type changes classified as preserving useful information] are reported but accepted. No report claims that undetected loss is impossible. See [examples and detection limits](./docs/conversions.md) and [backend integration](./docs/backend-integration.md).

## 2. Custom schema ingestion

### Register a schema

`POST /system/schema` takes multipart `file` and optional `name` (default `default`). The filename selects the parser. Supported schema inputs are `.proto`, `.capnp`, `.graphql`, and example JSON values saved as `.json` or `.avro`. This endpoint registers schemas; it does not upload arbitrary binary data files. See [parseSchema](./cmd/server/main.go).

For `.json` and `.avro`, the parser derives field names and types from example JSON values. It does not interpret JSON Schema keywords or Avro schema declarations. For example, save this as `user.json` (or `user.avro`) and upload it as the `file` field:

```json
{"id":42,"name":"Ada","active":true}
```

For a named Protobuf type, save this as `user.proto`:

```proto
syntax = "proto3";
message User {
  int32 id = 1;
  string name = 2;
  bool active = 3;
}
```

Register it and convert JSON using its `User` type:

```bash
curl --fail-with-body http://localhost:8080/system/schema \
  -F "name=user" -F "file=@user.proto"

curl --fail-with-body -OJ \
  "http://localhost:8080/morph/json/protobuf?schema=user&type=User" \
  -F "file=@data.json"
```

Registration returns `200` with a JSON object containing `status: "registered"`, `name`, `version`, and `format: "protobuf"`. The version is a full 64-character SHA-256 hash [identifier calculated from the parsed schema]. Copy the actual returned value for lifecycle operations; no fixed example version will match your schema.

Registration makes the version active. Re-registering a retained equivalent schema reuses its version rather than appending a duplicate. Stored versions include original schema bytes and metadata. Persistence failures return `500`; oversized uploads return `413`; invalid schema input returns `422`. Set `REGISTRY_COMPATIBILITY` to `backward`, `forward`, or `full` for transitive [checked against every retained version] registration policies. It defaults to `none`. Policy rejection returns `409` with paths, directions, historical versions, and reasons. See [registry durability and policy rules](./docs/registry.md).

### List schema versions

`GET /system/schema?name=user` returns `200` and the named schema's metadata array. Entries include `tenant`, `name`, `version`, `format`, `raw_content`, `timestamp`, and optional `active` and `deprecated`. Original bytes in `raw_content` appear as base64. An unknown name may return JSON `null`, not `404`. This endpoint does not list every name.

```bash
curl --fail-with-body "http://localhost:8080/system/schema?name=user"
```

See [metadata and listing](./internal/registry/registry.go).

### Activate a version

`POST /system/schema/activate?name=user&version=HASH` requires the full name and version. Replace `HASH` with a returned version:

```bash
curl --fail-with-body -X POST \
  "http://localhost:8080/system/schema/activate?name=user&version=HASH"
```

Success returns `200` with `{"status":"activated","name":"user","version":"HASH"}`. The selected version becomes active and is no longer deprecated. A registry error returns `400`. See [activation](./internal/registry/registry.go).

### Deprecate a version

`POST /system/schema/deprecate?name=user&version=HASH` marks that version deprecated [retained but marked for retirement]:

```bash
curl --fail-with-body -X POST \
  "http://localhost:8080/system/schema/deprecate?name=user&version=HASH"
```

Success returns `200` with `{"status":"deprecated"}`. Deprecation does not delete the version or remove it from active lookup. A registry error returns `400`. There is no HTTP endpoint for deleting a schema version. See [deprecation](./internal/registry/registry.go).

### Compare versions

`GET /system/schema/diff?name=user&from=OLD_HASH&to=NEW_HASH` requires two stored versions:

```bash
curl --fail-with-body \
  "http://localhost:8080/system/schema/diff?name=user&from=OLD_HASH&to=NEW_HASH"
```

Success returns a JSON object with `diff` containing `added`, `removed`, and `changed` field paths, plus the existing `compatibility` classification. `assessment` adds a format-aware classification and directional issues for this pair. Missing versions return `404`. A pairwise result does not guarantee acceptance against every historical version. See [policy rules and limits](./docs/registry.md#compatibility-policies).

## 3. Real-time GraphQL subscriptions (WebSockets)

### Subscription requests

`GET /graphql/subscriptions` upgrades to WebSocket [connection kept open for live messages]. Use a WebSocket client, not an ordinary curl download. The server uses RFC 6455 frames [individual messages on the connection]. See [connection handling](./internal/network/websocket.go) and the [working subscription walkthrough](./examples/README.md#subscribe-to-live-events).

Query parameters:

| Parameter | Meaning |
| :--- | :--- |
| `schema` | Registered schema name; defaults to `default` |
| `target` | Output format; defaults to `graphql` |
| `source` | Optional override for the event's source format |
| `sourceType` / `targetType` | Named source decoding type / target projection and encoding type |
| `batchSize` | Container events per output; defaults to 16 for Avro, Parquet, HDF5 and 1 otherwise |

Use the exact advertised format identifiers here. An explicitly requested missing schema returns `404` before upgrade. Batch sizes must be 1 through 64. Use `batchSize=1` when each container event needs immediate output. There is no timer-based flush of a partial batch. Each connection permits 32 subscriptions; the process permits 64 connections. See [resource limits](./docs/security.md#resource-limits).

With a bound schema, `sourceType` selects the event decoding type. For every target other than `graphql`, including `json`, `targetType` selects the schema type used for projection before encoding. If it is omitted, the broker tries the event field name as the type name. For `subscription { transactionUpdated { id name } }` with `transactionUpdated: Transaction`, use `target=json&targetType=Transaction`; the fallback `transactionUpdated` does not name the `Transaction` type and delivery can fail. The `graphql` target resolves the return type from the schema's `Subscription` field instead. See [event projection](./internal/stream/broker.go).

Send these JSON text messages in order:

```json
{"type":"connection_init"}
```

The server replies `{"type":"connection_ack"}`. Then send:

```json
{"id":"sub_1","type":"subscribe","payload":{"query":"subscription { transactionUpdated { id name } }"}}
```

The query must be a subscription. Use `payload.operationName` when selecting among named operations. Supported selections include aliases and fragments. With a bound schema, the server validates selected fields, projects the event to the schema, and filters the result to the selection before encoding. Final output still depends on the encoder: schema-bound Avro can include unselected target fields as null, while schema-bound Parquet retains target-schema columns and fills missing booleans with `false`, numbers with `0`, and strings with `""`. Without a bound schema, projection and selection filtering are skipped, so extra event fields may appear. `start` is accepted as an alias for `subscribe`. Reusing an ID replaces that subscription. See [subscription parsing](./internal/stream/graphql.go), [Avro encoding](./internal/codec/avro.go), and [Parquet encoding](./internal/codec/parquet.go).

End a subscription with `{"id":"sub_1","type":"complete"}`; `stop` is also accepted. The socket remains open. Invalid subscriptions produce an `error` message with the subscription ID and `payload.message`.

### Event output

GraphQL emits `next` text messages. In this example, no default schema is registered, so `schemaVersion` is `unknown` and the event happens to contain only `id` and `name`. The selection alone does not exclude extra event fields in this case:

```json
{"id":"sub_1","type":"next","payload":{"data":{"transactionUpdated":{"id":42,"name":"Ada"}}},"extensions":{"eventId":"evt-1","cursor":"evt-1","schemaVersion":"unknown"}}
```

JSON and OData also emit `next` text envelopes, with data under the event type name. Binary targets emit binary messages, not base64 JSON. The layout is:

```text
bytes 0..3    ASCII "OMNI"
byte 4        envelope version 1
bytes 5..6    JSON header length, unsigned 16-bit big-endian
next bytes    JSON header
rest          raw target-format bytes
```

The header contains `eventId`, `cursor`, `eventType`, `format`, `schema`, and `schemaVersion`. Use [DecodeBinaryEnvelope](./internal/stream/broker.go) as the decoding reference.

Delivery is best effort, at most once [an event may be missed, never replayed]. Full queues drop older events. IDs are deduplicated within the subscription's bounded remembered set. There is no replay or resume; `cursor` is only a label. A subscription binds the active schema version when its connection is established. Deprecation keeps delivery active. If the bound version is removed from the registry, the next publication stops delivery for that subscription; an error message or WebSocket closure is not guaranteed. The server pings every 20 seconds. See [broker behavior](./internal/stream/broker.go), [subscription state](./internal/stream/subscription.go), and [connection deadlines](./cmd/server/main.go).

### Event injection

`POST /dev/events` is for local testing. It is disabled by the supplied Compose and Render configurations. Production requires `OMNI_DEV_EVENTS=1` and a valid token to enable it. When tenant tokens are configured, only the administrator may publish. Select event scope with `X-Tenant-ID` or `tenant`; subscribers receive only events in their own tenant scope. An omitted tenant targets the unscoped stream, not all tenants. Keep injection disabled on public deployments. See [event handling](./cmd/server/main.go).

For local testing only, set `OMNI_DEV_EVENTS=1`, restart the server, and publish:

```bash
curl --fail-with-body http://localhost:8080/dev/events \
  -H "Content-Type: application/json" \
  -d '{"type":"transactionUpdated","data":{"id":42,"name":"Ada"},"format":"json","id":"sample-1"}'
```

The JSON envelope accepts `type`, `data`, optional `format` (default `json`), and optional `id`. Missing data becomes `{}`. For binary input, send raw bytes with `?source=cbor&type=transactionUpdated`. `X-Event-Format` is a fallback for `source`. Missing binary event type defaults to `event`.

Success returns `200` with `application/json` and body `{"status":"published"}`. It confirms publication, not receipt by every subscriber. Decode or encoding errors can drop individual subscriber delivery. Event bodies are limited to 5 MiB; unreadable or oversized raw event bodies return `400`.

### Operations & telemetry

### Health

`GET /healthz` returns `200`, `application/json`, and `{"status":"ok","metrics":{...}}`. This checks that the server handles requests, not registry readiness.

### Readiness

`GET /readyz` returns `200`, `application/json`, and `{"status":"ready","registry":"<storage path>"}` when the registry is initialized. Otherwise it returns `503` with `registry not loaded`.

### Metrics

`GET /metrics` returns `200` and `application/json`. Fields include `http_requests_total`, `websocket_conns_active`, `schemas_registered_total`, `events_published_total`, `events_dropped_total`, and `conversion_failures_total`.

`latency_ms` has `parse`, `convert`, `encode`, `stream`, and `http`, each containing `count`, `p50`, `p95`, and `p99`. Percentiles [times below which a percentage of samples fall] use up to 4,096 retained timings. New counters include `requests_observed_total`, `client_errors_total`, `server_errors_total`, and `registry_errors_total`. Counts reset on restart. HTTP time for a WebSocket covers the connection lifetime. See [measurement scope and repeatable workloads](./docs/benchmarks.md).

## 4. HTTP status codes & error handling

Most failures are plain text bodies from the server, not a standard JSON error object. A request ID is included by middleware [code run around each request]. See [handlers](./cmd/server/main.go).

| Status | Meaning |
| :--- | :--- |
| `200` | Successful conversion or operation |
| `400` | Invalid conversion, missing data/type, malformed upload, empty encoded result, or lifecycle error |
| `401` | Missing or incorrect token, or production without configured token |
| `403` | Event injection disabled |
| `404` | Named schema or compared version missing, or unknown route |
| `405` | Wrong method on handlers that enforce methods |
| `409` | Registration rejected by configured compatibility policy |
| `413` | Schema upload exceeds the body limit |
| `422` | Invalid schema registration or strict-mode detected loss |
| `429` | Client rate limit exhausted; follow `Retry-After` |
| `500` | Registry persistence or non-CBOR target encoding failure |
| `503` | Registry not initialized or concurrent request capacity exhausted |

Unknown source and target identifiers return `400`. Encoding errors involving CBOR return `400`. Other unsupported target values may still produce `500`; consult format limits and inspect the response. Use `curl --fail-with-body` to fail on error responses while retaining their text.

## Configuration

| Variable | Behavior |
| :--- | :--- |
| `PORT` | Server port; default `8080` |
| `REGISTRY_PATH` | Schema registry file; default `registry_store.json` |
| `OMNI_ENV` | `production` requires a token and restricts event injection |
| `OMNI_API_TOKEN` | Required token on protected routes when configured |
| `OMNI_DEV_EVENTS` | `0` disables injection; `1` explicitly permits it in production |
| `OMNI_TENANT_TOKENS` | JSON map of tenant names to distinct scoped secret tokens |
| `OMNI_TRUSTED_PROXIES` | Trusted proxy CIDR ranges; empty ignores forwarded addresses |
| `REGISTRY_COMPATIBILITY` | `none` (default), `backward`, `forward`, or `full` registration policy |

See [server defaults](./cmd/server/main.go), [Docker Compose](./Docker/docker-compose.yml), and [Render configuration](./render.yaml). Compose stores the registry in a named volume. Render selects the free Singapore service, builds `main`, and disables automatic deployment. Its registry file is under `/tmp` with no persistent disk configured. Keep original schema files for re-registration.

The image runs as UID/GID `65532:65532` and includes a shell-free readiness probe. See [container smoke tests](./docs/containers.md), [backup and restore](./docs/registry.md#backup-and-restore), and [private backend integration](./docs/backend-integration.md). Registry storage supports one writer process; do not share a file among replicas.

## Performance measurements

The [README](./README.md#statistics-and-performance) shows HTTP times for two different conversions. Each sample used `{"name":"Ada","id":42,"ok":true}`, a reused HTTP client and batches of 10 concurrent requests. Timing ends after the client reads the full response body. The median, p95 and p99 show how long 50%, 95% and 99% of requests took to finish.

### Docker results

The [Compose gateway](./Docker/docker-compose.yml) passed all 100 ordered format pairs in the [HTTP matrix](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/morph_matrix_test.go). The timing run used a fresh container, three warm-up requests and ten batches of ten requests to `POST /morph/json/cbor`. All 100 measured responses returned HTTP 200 and the expected CBOR fields. The client used the 50th, 95th and 99th sorted times.

| Docker measurement | [Previous sample](https://github.com/Roonil03/Omni-schema/blob/a16c83680d36f95b486b7273c47c08562c9436d0/API_DOCUMENTATION.md#performance-measurements) | [Retested code](https://github.com/Roonil03/Omni-schema/tree/a16c83680d36f95b486b7273c47c08562c9436d0) |
| :--- | ---: | ---: |
| JSON → CBOR median | 0.660 ms | 1.334 ms |
| JSON → CBOR p95 | 3.414 ms | 4.904 ms |
| JSON → CBOR p99 | 6.840 ms | 5.811 ms |
| CBOR encode and decode | 1,259 ns/op | 2,153 ns/op |
| Memory allocated per round trip | 1,504 bytes | 1,792 bytes |
| Allocations per round trip | 31 | 32 |

The [CBOR benchmark](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/internal/codec/cbor_test.go) encodes and decodes the same record in memory. Three runs in Docker with Go 1.25 on Linux/amd64 and an Intel i9-11900H measured 2,176, 2,148 and 2,153 nanoseconds per operation. The table uses the median. Machine load and client timing can affect these small samples.

Follow the [local test guide](./test_context.md#start-from-the-checkout) to restore `internal/codec/cbor_test.go` and its helper files `internal/codec/matrix_test.go` and `internal/codec/roundtrip_test.go`. Run this command from the repository root in Bash.

```bash
docker run --rm -v "$PWD:/app:ro" -w /app golang:1.25 \
  go test ./internal/codec -run '^$' -bench '^BenchmarkCBORRoundTrip$' -benchmem -count=3
```

### Hosted results

The [historical Render sample](https://github.com/Roonil03/Omni-schema/blob/54b06cde4518cca5b0748dc34d153c70c62dcfcb/README.md) used one warm-up request and 30 measured requests to `POST /morph/json/graphql`. All 30 succeeded. Median latency was 268.182 ms and p95 was 778.669 ms. The Docker retest covered local requests only.

[README](./README.md) · [Credits](./Credits.md) · [Contributing](./CONTRIBUTING.md)
