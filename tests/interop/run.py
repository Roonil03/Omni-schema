"""Independent writer/reader checks, with explicit negative conformance cases."""
import os
from pathlib import Path
import subprocess
import tempfile

import fastavro
from google.protobuf import descriptor_pb2, descriptor_pool, message_factory
import h5py
import pyarrow as pa
import pyarrow.parquet as pq


RECORDS = [
    dict(id=2**63-1, delta=-(2**63), label="नमस्ते 世界", active=True, value=1.25, blob=b"\x00\xff"),
    dict(id=-(2**63), delta=2**63-1, label="", active=False, value=-3.5, blob=b""),
    dict(id=0, delta=0, label="null blob", active=False, value=0.0, blob=None),
]


def protobuf_class():
    fd = descriptor_pb2.FileDescriptorProto(name="record.proto", syntax="proto3")
    msg = fd.message_type.add(name="Record")
    field = descriptor_pb2.FieldDescriptorProto
    types = [field.TYPE_INT64, field.TYPE_SINT64, field.TYPE_STRING,
             field.TYPE_BOOL, field.TYPE_DOUBLE, field.TYPE_BYTES]
    for number, (name, typ) in enumerate(zip(RECORDS[0], types), 1):
        msg.field.add(name=name, number=number, type=typ, label=field.LABEL_OPTIONAL)
    pool = descriptor_pool.DescriptorPool()
    pool.Add(fd)
    return message_factory.GetMessageClass(pool.FindMessageTypeByName("Record"))


def expect_rejection(label, reader):
    try:
        reader()
    except (OSError, ValueError, pa.ArrowException) as err:
        print(f"EXPECTED UNSUPPORTED: {label}: {type(err).__name__}")
    else:
        raise AssertionError(f"{label} unexpectedly accepted; update conformance expectations")


def main():
    root = Path(__file__).resolve().parents[2]
    record = protobuf_class()
    with tempfile.TemporaryDirectory(prefix="omni-interop-") as temp:
        directory = Path(temp)
        (directory / "external.pb").write_bytes(record(**RECORDS[0]).SerializeToString())
        (directory / "external_defaults.pb").write_bytes(record(**RECORDS[1]).SerializeToString())
        schema = dict(type="record", name="Record", fields=[
            dict(name="id", type="long"), dict(name="delta", type="long"),
            dict(name="label", type="string"), dict(name="active", type="boolean"),
            dict(name="value", type="double"), dict(name="blob", type=["null", "bytes"]),
        ])
        with (directory / "external.avro").open("wb") as out:
            fastavro.writer(out, schema, RECORDS, codec="null", sync_interval=1)
        pq.write_table(pa.Table.from_pylist(RECORDS), directory / "external.parquet",
                       compression=None, use_dictionary=False)
        with h5py.File(directory / "external.h5", "w") as out:
            out.create_dataset("id", data=[r["id"] for r in RECORDS])
            out.create_dataset("value", data=[r["value"] for r in RECORDS])

        subprocess.run(["go", "test", "-count=1", "-v", "./tests/interop"], cwd=root,
                       env={**os.environ, "OMNI_INTEROP_DIR": str(directory)}, check=True)

        assert record.FromString((directory / "omni.pb").read_bytes()) == record(**RECORDS[0])
        assert record.FromString((directory / "omni_defaults.pb").read_bytes()) == record(**RECORDS[1])
        with (directory / "omni.avro").open("rb") as inp:
            assert list(fastavro.reader(inp)) == RECORDS
        print("PASS: independent Protobuf and Avro readers decoded Omni output")
        expect_rejection("PyArrow reading Omni Parquet", lambda: pq.read_table(directory / "omni.parquet"))
        expect_rejection("h5py reading Omni HDF5", lambda: h5py.File(directory / "omni.h5", "r"))


if __name__ == "__main__":
    main()
