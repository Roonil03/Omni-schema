# Schema registry operational guide

The registry has an in-memory history for each schema name (including its tenant
prefix) and a single JSON snapshot at `REGISTRY_PATH`. The server provides
registration, lookup, activation, deprecation and pairwise diff endpoints; see
[API documentation](../API_DOCUMENTATION.md).

## Persistence contract

- Register, activate, deprecate and delete are serialized within one registry
  instance. They construct a candidate state, write it to a unique temporary file
  in the same directory, flush and close that file, replace the primary snapshot
  by rename, and then publish the state to readers. A failure before replacement
  leaves the previous in-memory state intact, including version lists and active
  and deprecated flags. No successful HTTP response is sent before the
  registration has committed.
- Snapshot version 3 contains original schema bytes, schema names and versions,
  timestamps, active/deprecated flags, the active-version index, and a SHA-256
  checksum of the serialized contents (excluding the checksum field). The checksum
  detects accidental corruption; it is not an authenticity or tamper-proof
  signature. Loads reconstruct all UIRs from the original bytes and verify
  structural consistency before replacing memory.
- Legacy array (v1) and snapshot (v2) files remain readable. Their existing
  version IDs are preserved, identical repeated version IDs are normalized, and
  the active index is authoritative over stale legacy flags. A successful mutation
  rewrites the snapshot in v3. Preserve an old-format backup before upgrading if
  you need to roll back to an older executable.
- An invalid, unsupported, or incomplete primary file causes load to fail. The
  registry reports not ready and refuses mutations until a successful reload.
  A good primary wins over abandoned temporary files; a missing primary with
  abandoned temporary files is treated as incomplete storage, not a fresh
  registry. A missing primary without temporary files is a fresh registry.
- Registering the same current schema is idempotent; registering a previously
  stored version reactivates it without creating a duplicate version. JSON object
  order does not affect newly computed versions. Declared field/array order and
  sample values remain part of the hash.
- Deprecation marks a version but does not remove it from active lookup. Explicit
  activation clears its deprecation flag. Deleting the active version selects
  the last remaining version; deleting the final version removes the name.

## Deployment and durability limits

Use a persistent volume and an existing writable parent directory for
`REGISTRY_PATH`. The default path is `registry_store.json`. Keep only one
server process writing a particular snapshot: the mutex protects goroutines in
one process, not multiple processes, replicas or network filesystem clients.
There is no distributed consensus, file locking, journal, automated repair,
or point-in-time recovery. Each successful write serializes all schema history,
so memory, file size and write latency grow with the total history.

Replacement is atomic on filesystems/platforms that provide atomic same-directory
rename. The temporary file is flushed before replacement and directory syncing is
attempted afterward, but not all operating systems or filesystems support syncing
directories, and power-loss guarantees depend on the storage stack. Do not treat
this implementation as a replicated durable database. A single writer using
local persistent storage is the intended deployment.

## Backup and restore

1. Stop the registry writer (or otherwise guarantee no pending writes).
2. Copy the primary snapshot to a separate storage location. Restrict backup
   permissions: the original schema contents are present in base64, not encrypted.
   Maintain multiple known-good backups independently of the runtime volume.
3. Test recovery periodically by starting an isolated registry process with the
   copy as its `REGISTRY_PATH`. Verify readiness, known schema versions and their
   active/deprecated flags. Do not allow two processes to write the same path.

To recover from an invalid snapshot, stop the service, preserve the original
primary and temporary files for diagnosis, copy a known-good primary backup into
place, and restart. Confirm the restored version history and readiness before
resuming writes. A temporary file is uncommitted and never automatically promoted;
do not assume it is a valid committed backup. If starting an intentionally empty
registry after a missing-primary/abandoned-temp failure, archive the temporary
artifacts first and use a fresh path. Schema history after the last backup may be
lost.

## Compatibility policies

Set the optional server environment variable `REGISTRY_COMPATIBILITY` to
`none`, `backward`, `forward`, or `full`. It defaults to `none`: registrations
remain permissive. A non-default policy compares a proposed new version with
**every retained historical version of that same name**, including deprecated
versions, not just the current active version. Cross-tenant histories are
independent. Rejections identify the historical version, direction, field path
and reason and do not change memory or disk. Changing the policy does not rewrite
or validate history retroactively; an idempotent registration of the current
version is not a new change. Explicit lifecycle actions remain available.

- Backward: an old writer's data can be read using the new schema; for GraphQL,
  old clients can still use the new schema.
- Forward: a new writer's data can be read using the old schema; for GraphQL,
  new clients can use the old schema.
- Full: both directions hold.

The assessment operates on the supported parser/UIR subset. It is a conservative
schema-evolution check, not proof that arbitrary external protocol readers or
writers interoperate.

### Format-specific rules

- Protobuf: compare declared field types (including zigzag/fixed-width
  distinctions), numeric tags, names, repeated cardinality, requiredness and
  oneof membership, enum names/numbers, nested definitions, package/syntax and
  RPC signatures. Optional field additions/removals can be compatible via
  unknown-field/default behavior, but reused or renumbered tags are rejected;
  even wire-compatible field renames are considered breaking for named access.
  Changing proto2/proto3 syntax is conservatively incompatible. Reserved ranges,
  imported definitions, defaults and arbitrary custom options are not fully
  preserved by lowering and are not validated here.
- Cap'n Proto: compare ordinal, name, declared type and nested/list distinctions.
  New fields are permitted when old readers can skip them and new readers can
  obtain their default values. Layout, schema IDs and annotations beyond the
  parsed subset are not modelled.
- GraphQL: compare definitions, named and nested list types, output fields,
  input objects, arguments, enum/union members, interfaces and explicit root
  operation mappings. Adding output fields is backward-compatible; removing them
  is not. Removing input fields or adding required inputs is incompatible for
  existing clients. Output non-null constraints may strengthen, while input
  constraints may relax; nested lists are checked recursively. Supported scalar
  argument and input-field defaults are preserved in version fingerprints;
  changing or removing an existing default is conservatively incompatible.
  Composite defaults and defaults on output fields are rejected by the parser.
  This is schema governance, not a GraphQL argument execution engine. Enum/union checks
  preserve existing members directionally without full input/output usage
  analysis; custom directives and execution semantics are outside scope.
- JSON, OData and JSON-shaped Avro registrations: these parsers expose sample
  object/value shapes, not full formal JSON Schema, OData EDM or Avro resolution
  contracts. All observed reader object keys are considered required, unknown
  writer keys are ignored, nested types and observed array element shapes are
  compared, and changes of scalar sample values are compatible. Empty versus
  nonempty arrays are conservatively incompatible because the element type cannot
  be inferred. Comparisons have a finite work budget; an exhausted comparison is
  rejected rather than treated as compatible. This does not validate formal
  schema keywords, Avro aliases, defaults or union resolution.
- Switching registered formats is incompatible under any non-default policy.

Use the pairwise diff endpoint to inspect a specific old/new pair. A successful
pairwise comparison does not imply acceptance by a transitive registration
policy if another retained version is incompatible.

## Database follow-up

The supported deployment remains a single process with local persistent storage.
A database is a separate change when multiple replicas, transactions across
services, or large histories become requirements. It needs a storage interface,
migrations, recovery tests, and a deployment/driver policy compatible with the
project's standard-library-only production constraint. `database/sql` does not
bundle database drivers. No existing requirement here justifies adding a new
external storage service or changing the dependency rule as part of this update.
