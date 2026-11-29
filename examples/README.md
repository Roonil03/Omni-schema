# Omni-Schema examples

These examples use the local Docker Compose gateway at `http://localhost:8080`, with no API token. Run commands from the repository root. Start the service in terminal 1 and wait for it to listen on port 8080:

```bash
docker compose -f Docker/docker-compose.yml up --build
```

The shell commands below use Bash. On Windows PowerShell, use `curl.exe` in place of `curl`; all commands are single lines, so no line-continuation translation is needed. Create each named file in the repository root with the contents shown (using an editor works in either shell). Docker commands and the browser JavaScript are identical in both environments. The hosted example includes its own PowerShell version because environment-variable syntax differs.

## Convert a payload

Create `data.json`:

```json
{"id":42,"name":"Ada","active":true}
```

In terminal 2, convert it to any of the ten supported targets. Each download has a distinct filename so JSON, OData, and the original input cannot collide:

```bash
curl --fail -X POST http://localhost:8080/morph/json/msgpack -F "file=@data.json" -o data.msgpack
curl --fail -X POST http://localhost:8080/morph/json/protobuf -F "file=@data.json" -o schemaless.pb
curl --fail -X POST http://localhost:8080/morph/json/graphql -F "file=@data.json" -o local.graphql
curl --fail -X POST http://localhost:8080/morph/json/avro -F "file=@data.json" -o data.avro
curl --fail -X POST http://localhost:8080/morph/json/odata -F "file=@data.json" -o data.odata.json
curl --fail -X POST http://localhost:8080/morph/json/capnproto -F "file=@data.json" -o data.capnp
curl --fail -X POST http://localhost:8080/morph/json/parquet -F "file=@data.json" -o data.parquet
curl --fail -X POST http://localhost:8080/morph/json/hdf5 -F "file=@data.json" -o data.h5
curl --fail -X POST http://localhost:8080/morph/json/cbor -F "file=@data.json" -o data.cbor
curl --fail -X POST http://localhost:8080/morph/json/json -F "file=@data.json" -o converted.json
```

Every format is also accepted as a source, giving 100 source-to-target routes. See the [complete conversion matrix](../API_DOCUMENTATION.md#complete-conversion-matrix-100-pairwise-routes) and format aliases in the API documentation. Supported values depend on the source and target format.

Decode the CBOR download back into JSON while preserving `data.json` and `data.cbor`:

```bash
curl --fail -X POST http://localhost:8080/morph/cbor/json -H "Content-Type: application/cbor" --data-binary "@data.cbor" -o roundtrip.json
```

`roundtrip.json` contains the same `id`, `name`, and `active` values as the input; field order may differ. Use `--data-binary` to preserve all CBOR bytes. Large 64-bit JSON integers and nested empty arrays are preserved. Invalid CBOR input and unsupported CBOR-to-target combinations described in [CBOR limits](../API_DOCUMENTATION.md#cbor-limits) return `400`; other format failures can have different statuses. CBOR byte strings become base64 text in JSON. HTTP GraphQL output is generated SDL (schema text), rather than a payload round trip.

## Use a Protobuf schema

Create `user.proto`:

```proto
syntax = "proto3";

message User {
  int32 id = 1;
  string name = 2;
  bool active = 3;
}
```

Register it, then select both the schema and message type while converting:

```bash
curl --fail -X POST http://localhost:8080/system/schema -F "name=user" -F "file=@user.proto"
curl --fail -X POST "http://localhost:8080/morph/json/protobuf?schema=user&type=User" -F "file=@data.json" -o user.pb
```

The registration response contains `"status":"registered"`. `user.pb` uses the field numbers and types from `User`; it is separate from the earlier `schemaless.pb`, which infers its layout from the payload. Fields outside the selected schema are dropped when at least one field matches. If the projection cannot produce any Protobuf bytes, the gateway returns `400 Bad Request` instead of an empty file.

## Subscribe to live events

This local example uses a browser's built-in WebSocket client. It needs no issued token. Complete these steps in order so the schema exists and the subscription is active before publishing an event.

1. Enable local event injection before connecting. Compose normally sets `OMNI_DEV_EVENTS=0`. Stop the running Compose command with Ctrl+C in terminal 1. Create `compose.events.yml` in the repository root:

   ```yaml
   services:
     omni-schema:
       environment:
         OMNI_DEV_EVENTS: "1"
   ```

   Restart in terminal 1 with this local override, and wait for the server to listen:

   ```bash
   docker compose -f Docker/docker-compose.yml -f compose.events.yml up --build --force-recreate
   ```

2. Create `transactions.graphql`:

   ```graphql
   type Transaction {
     id: Int!
     name: String!
     active: Boolean!
   }

   type Subscription {
     transactionUpdated: Transaction
   }
   ```

   In terminal 2, register it under the name `transactions`:

   ```bash
   curl --fail -X POST http://localhost:8080/system/schema -F "name=transactions" -F "file=@transactions.graphql"
   ```

   Expect a JSON response with `"status":"registered"`, `"name":"transactions"`, and a version value.

3. Open `http://localhost:8080/healthz` in a browser, then open its developer console. Run this JavaScript on that local page:

   ```javascript
   var ws = new WebSocket("ws://localhost:8080/graphql/subscriptions?schema=transactions&target=graphql");
   ws.onopen = () => ws.send(JSON.stringify({type: "connection_init"}));
   ws.onmessage = ({data}) => {
     var message = JSON.parse(data);
     console.log(message);
     if (message.type === "connection_ack") {
       ws.send(JSON.stringify({
         id: "sub_1",
         type: "subscribe",
         payload: {query: "subscription { transactionUpdated { id name } }"}
       }));
     }
   };
   ws.onerror = console.error;
   ```

   The console first receives `{"type":"connection_ack"}`. In terminal 1, wait for the server log `Added subscription sub_1 schema=transactions:...` before continuing. There is no separate subscription-ready message, and events published before registration are not replayed.

4. Leave the browser connection open. In terminal 2, create `event.json`:

   ```json
   {"type":"transactionUpdated","data":{"id":42,"name":"Ada","active":true}}
   ```

   Publish from that separate terminal:

   ```bash
   curl --fail -X POST http://localhost:8080/dev/events -H "Content-Type: application/json" --data-binary "@event.json"
   ```

   The publisher returns `{"status":"published"}`. The browser receives a `next` frame with this content (plus an `extensions` object containing event metadata):

   ```json
   {"id":"sub_1","type":"next","payload":{"data":{"transactionUpdated":{"id":42,"name":"Ada"}}}}
   ```

   The unselected `active` field is omitted. When finished, run `ws.close()` in the browser console. Stop terminal 1 with Ctrl+C, then restart the ordinary configuration to disable injection:

   ```bash
   docker compose -f Docker/docker-compose.yml up --force-recreate
   ```

Use the override only for local testing. The supplied Render configuration uses production authentication and disables event injection.

## Call the hosted deployment

Obtain the deployment's HTTPS base URL and API token from its owner. Set `OMNI_BASE_URL` to that confirmed URL without a trailing slash and set `OMNI_API_TOKEN` to the issued token. The repository does not establish a trusted public deployment URL. Keep credentials out of committed files.

For Bash, after setting those environment variables:

```bash
curl --fail -X POST "$OMNI_BASE_URL/morph/json/graphql" -H "Authorization: Bearer $OMNI_API_TOKEN" -F "file=@data.json" -o hosted.graphql
```

For Windows PowerShell, set the variables in the current shell and run:

```powershell
$env:OMNI_BASE_URL = 'https://OWNER-CONFIRMED-HOST'
$env:OMNI_API_TOKEN = 'OWNER-ISSUED-TOKEN'
curl.exe --fail -X POST "$env:OMNI_BASE_URL/morph/json/graphql" -H "Authorization: Bearer $env:OMNI_API_TOKEN" -F "file=@data.json" -o hosted.graphql
```

Replace both placeholder values before running the PowerShell request. `hosted.graphql` contains SDL and is separate from the local `local.graphql` download. Protected hosted requests require the owner's token; the local examples above use the supplied token-free Compose setup.
