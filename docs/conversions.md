# Conversion fidelity and wire interoperability

Omni's UIR is a useful common representation, but converting between formats is not equivalent to preserving every property of the source protocol. Internal round trips and independent interoperability are different claims.

## Independently verified wire subset

Run the optional independent integration suite from the repository root (requires a Go toolchain and [uv](https://docs.astral.sh/uv/)):

```sh
uv run --no-project --python 3.12 --with-requirements tests/interop/requirements.txt python tests/interop/run.py
```

The isolated Python runtime uses pinned versions of Google's protobuf, fastavro, PyArrow, h5py and NumPy. It writes external fixtures into a temporary directory; the Go tests decode these, independently build UIR records, and encode them. The Python libraries then decode the Go output. The fixtures cover Unicode, the signed 64-bit endpoints, empty strings and bytes, implicit proto3 defaults and explicit Avro nulls. No third-party Go runtime dependencies are required. `go test ./...` does not download these packages; the independent fixture test skips until run through the Python script.

- **Protobuf:** Google protobuf 5.29.5 verifies both directions for a schema-driven scalar record (signed 64-bit and zigzag integers, UTF-8 text, boolean, double and bytes). This is not general protobuf compatibility: packed repeated fields, maps, nested messages, presence and unknown-field preservation require separate conformance coverage. Schema-free wire inference cannot recover names or all types.
- **Avro:** fastavro 1.10.0 independently verifies both directions for uncompressed OCF flat records, including scalar types, bytes and a nullable union. External multiblock records and primitive (nonunion) field declarations are tested. Compression codecs other than null, nested structures, collection types, named references and schema resolution are not supported by this codec. Logical types decode as their underlying physical type with an annotation; there is no promise of logical-type preservation. Invalid Avro field names are escaped to `_omni_` followed by hex-encoded original UTF-8 bytes (including names already beginning `_omni_` to avoid collisions), with an `omni.original_name` schema property so Omni can restore the key. Other readers see the escaped name. Multirow inferred schemas are based on the first record; later-only fields are omitted and reported.
- **Parquet:** the implementation is a custom Omni columnar layout using `PAR1` framing, not Apache Parquet's Thrift metadata/data page format. PyArrow 19.0.1 cannot read Omni output; Omni rejects the standard PyArrow fixture. These are expected **negative** compatibility checks, not successful interoperable conversions.
- **HDF5:** the implementation is a custom Omni contiguous dataset directory, with an HDF5 signature and partial superblock layout, not an HDF5 object graph. h5py 3.13.0 cannot read Omni output; Omni rejects its standard fixture. These are expected **negative** compatibility checks.

The remaining protocol tests exercise internal conversion contracts; they do not establish broad third-party conformance.

## Known fidelity changes

Conversion reports distinguish lossless, safe coercion, lossy and unsupported operations. Entries carry a JSONPath-like field location (for example `$["items"][0]["id"]`), category and explanation. Schema projection reports unknown fields dropped, field renames, default substitutions, null substitution, numeric coercion and arithmetic precision loss when permitted. The format analysis describes known shape and metadata changes such as explicit nulls omitted by protobuf, schema-free field inference, a one-row collection collapsing to an object in the row-oriented file codecs, flat-only container limitations, unsigned integer range and byte/string transformations. Plain JSON encodes bytes as base64 and emits integers as exact decimal values; IEEE-754-only consumers may round integers larger than 2^53−1.

The report is intentionally bounded to 1,024 entries; `omitted` counts additional entries, while `kind` and `lossy` summarize all observed entries. The format analyzer also bounds traversal, reporting an unsupported assessment if it cannot complete. Reports use field paths and descriptions, not field values. This is a preflight assessment, not a proof of round-trip equivalence. Decoders may already have erased information before constructing the UIR, and external formats may have features the reader cannot understand. Unsupported input may be rejected without a conversion result. HTTP GraphQL synthesis returns SDL, not a data payload; it discards values in favor of schema definitions.

## Format detection

Detection recognizes Avro, Parquet and HDF5 family signatures and complete UTF-8 JSON documents. A family signature is not a guarantee that the contents conform to the external standard. GraphQL and OData JSON envelopes overlap plain JSON; an explicit format hint determines interpretation. Bare MessagePack, CBOR, Protobuf and Cap'n Proto are not assigned a format by speculative decoding. Ambiguous payloads, including single-byte JSON numeric values, require a source hint. A strict declared-source check rejects confidently conflicting signatures, then the declared parser validates structural correctness.

## Resource bounds and fuzz targets

Schema text is limited to 1 MiB and 64 nesting levels, even though the HTTP upload envelope permits 10 MiB. Binary decode budgets use 64 nesting levels, 100,000 node-work units, and 16 MiB of copied data. CBOR has its separate 100,000-item and depth-64 limits. Projection allows 100,000 work units, depth 128, and field paths up to 8,192 bytes. Analysis shares a 100,000-unit budget across traversal and container row/field comparisons; exhaustion is reported as unsupported. These are tested bounds, not a guarantee against every possible resource attack.

Binary decoder complexity budgets limit recursive decode work and copied data. The columnar readers additionally validate directory/footer extents, row and field counts, dense-cell counts, payload sizes and complete consumption before constructing rows; Avro validates its schema, block sizes/counts and union branches. Text schema readers limit input bytes and recursive nesting. WebSocket reads limit assembled message bytes and the number of fragmented data frames.

Normal tests run useful starting seeds. Optional local fuzz smoke checks:

```sh
go test ./internal/codec -run '^$' -fuzz FuzzBinaryContainerDecode -fuzztime 10s
go test ./internal/lexer -run '^$' -fuzz FuzzSchemaParsers -fuzztime 10s
go test ./internal/network -run '^$' -fuzz FuzzReadMessage -fuzztime 10s
```

Binary fuzz seeds cover MessagePack, Protobuf, Cap'n Proto, Avro, Parquet, and HDF5. The existing `FuzzCBOR` covers CBOR separately. Schema seeds cover Protobuf, GraphQL, and Cap'n Proto. Frame seeds cover single and fragmented messages. Fuzz functions limit generated inputs to 64 KiB so short local runs remain practical; normal regression tests cover larger configured limits. No independently verified interoperability is implied by a fuzz pass.
