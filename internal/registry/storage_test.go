package registry

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func registerRaw(t *testing.T, r *Registry, name, format, raw string, policy CompatibilityPolicy) *SchemaMetadata {
	t.Helper()
	root, err := rebuildRoot(&SchemaMetadata{Format: format, RawContent: []byte(raw)})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := r.RegisterWithPolicy(name, format, []byte(raw), root, policy)
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

func newDiskRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "registry.json")
	r := NewRegistry()
	r.StoragePath = path
	if err := r.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	return r, path
}

func snapshot(t *testing.T, r *Registry, name string) []byte {
	t.Helper()
	data, err := json.Marshal(r.List(name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTransactionalLifecycleRestart(t *testing.T) {
	r, path := newDiskRegistry(t)
	a := registerRaw(t, r, "acme/User", "protobuf", `message User { string id = 1; }`, PolicyNone)
	b := registerRaw(t, r, "acme/User", "protobuf", `message User { string id = 1; string label = 2; }`, PolicyBackward)
	registerRaw(t, r, "other/User", "json", `{"id":1,"name":"someone"}`, PolicyNone)
	if err := r.Deprecate("acme/User", b.Version); err != nil {
		t.Fatal(err)
	}
	if err := r.Activate("acme/User", a.Version); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, r, "acme/User")
	reopened := NewRegistry()
	reopened.StoragePath = path
	if reopened.Ready() {
		t.Fatal("unloaded persistent registry is ready")
	}
	if err := reopened.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	if !reopened.Ready() || !bytes.Equal(before, snapshot(t, reopened, "acme/User")) {
		t.Fatal("restart lost lifecycle metadata")
	}
	meta, ok := reopened.GetActive("acme/User")
	if !ok || meta.Version != a.Version || meta.Root.FindNamedType("User") == nil || meta.Tenant != "acme" {
		t.Fatalf("invalid active metadata after restart: %+v", meta)
	}
	old, _ := reopened.GetVersion("acme/User", b.Version)
	if old.Active || !old.Deprecated {
		t.Fatalf("invalid historical flags: %+v", old)
	}
	if _, ok := reopened.GetActive("other/User"); !ok {
		t.Fatal("unrelated tenant lost")
	}
	if err := reopened.DeleteVersion("acme/User", a.Version); err != nil {
		t.Fatal(err)
	}
	if err := reopened.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	meta, ok = reopened.GetActive("acme/User")
	if !ok || meta.Version != b.Version || !meta.Active || len(reopened.List("acme/User")) != 1 {
		t.Fatal("delete did not persist replacement active version")
	}
	if err := reopened.DeleteVersion("acme/User", b.Version); err != nil {
		t.Fatal(err)
	}
	if err := reopened.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.GetActive("acme/User"); ok || len(reopened.List("acme/User")) != 0 {
		t.Fatal("last-version deletion did not persist")
	}
}

func TestEveryMutationRollsBackOnPersistenceFailure(t *testing.T) {
	r, path := newDiskRegistry(t)
	a := registerRaw(t, r, "X", "json", `{"id":1}`, PolicyNone)
	b := registerRaw(t, r, "X", "json", `{"id":2}`, PolicyNone)
	good := readFile(t, path)
	before := snapshot(t, r, "X")
	// A directory cannot be atomically replaced with a regular file. This
	// reliably fails at the final rename even under elevated permissions.
	r.StoragePath = t.TempDir()
	for _, action := range []struct {
		name string
		run  func() error
	}{
		{"register", func() error {
			raw := []byte(`{"other":true}`)
			root, err := rebuildRoot(&SchemaMetadata{RawContent: raw, Format: "json"})
			if err != nil {
				return err
			}
			_, err = r.Register("X", "json", raw, root)
			return err
		}},
		{"activate", func() error { return r.Activate("X", a.Version) }},
		{"deprecate", func() error { return r.Deprecate("X", b.Version) }},
		{"delete-active", func() error { return r.DeleteVersion("X", b.Version) }},
		{"delete-historical", func() error { return r.DeleteVersion("X", a.Version) }},
	} {
		t.Run(action.name, func(t *testing.T) {
			if err := action.run(); err == nil {
				t.Fatal("expected persistence failure")
			}
			if !bytes.Equal(snapshot(t, r, "X"), before) {
				t.Fatal("failed mutation changed registry state")
			}
			active, _ := r.GetActive("X")
			if active.Version != b.Version || !active.Active || active.Deprecated {
				t.Fatal("failed mutation changed active flags")
			}
			if !bytes.Equal(readFile(t, path), good) {
				t.Fatal("committed backup was altered")
			}
		})
	}
	if err := r.Activate("X", "missing"); err == nil || !bytes.Equal(snapshot(t, r, "X"), before) {
		t.Fatal("missing activation changed state")
	}
	r.StoragePath = path
	if err := r.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, snapshot(t, r, "X")) {
		t.Fatal("original committed state did not restart")
	}
}

func TestInvalidSnapshotCannotPublishPartialStateOrOverwrite(t *testing.T) {
	r, path := newDiskRegistry(t)
	meta := registerRaw(t, r, "X", "json", `{"id":1}`, PolicyNone)
	before := snapshot(t, r, "X")
	backup := readFile(t, path)
	// The primary file remains authoritative even with a stale, incomplete
	// temporary file next to it.
	writeFile(t, path+".tmp-interrupted", []byte("{"))
	if err := r.LoadFromFile(path); err != nil {
		t.Fatal(err)
	}
	badChecksum := bytes.Replace(backup, []byte(`"name": "X"`), []byte(`"name": "Y"`), 1)
	for _, bad := range [][]byte{
		[]byte(`{`),
		[]byte(`{}`),
		[]byte(`{"format_version":99,"active":{},"schemas":[]}`),
		[]byte(`{"format_version":2,"active":{}}`),
		[]byte(`{"format_version":2,"active":{"X":"missing"},"schemas":[]}`),
		[]byte(`{"format_version":2,"active":{},"schemas":[null]}`),
		badChecksum,
	} {
		writeFile(t, path, bad)
		if err := r.LoadFromFile(path); err == nil || r.Ready() {
			t.Fatalf("accepted invalid snapshot %s", bad)
		}
		if !bytes.Equal(before, snapshot(t, r, "X")) {
			t.Fatal("invalid load partially replaced state")
		}
		if err := r.Deprecate("X", meta.Version); err == nil || !bytes.Equal(bad, readFile(t, path)) {
			t.Fatal("mutation overwrote corrupt primary")
		}
	}
	writeFile(t, path, backup)
	if err := r.LoadFromFile(path); err != nil || !r.Ready() {
		t.Fatalf("restored snapshot did not recover readiness: %v", err)
	}
	// No primary + an abandoned temporary is an interrupted write, not a
	// fresh empty registry. Fail closed and require operator recovery.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	interrupted := NewRegistry()
	interrupted.StoragePath = path
	if err := interrupted.LoadFromFile(path); err == nil || interrupted.Ready() {
		t.Fatal("interrupted creation treated as an empty registry")
	}
}

func TestLegacySnapshotsAndHistoricalVersionReuse(t *testing.T) {
	r := NewRegistry()
	a := registerRaw(t, r, "X", "json", `{"id":1,"label":"x"}`, PolicyNone)
	b := registerRaw(t, r, "X", "json", `{"id":2}`, PolicyNone)
	for _, version := range []int{1, 2} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.json")
			var value any = []*SchemaMetadata{a, b, a}
			if version == 2 {
				value = persistedRegistry{FormatVersion: 2, Active: map[string]string{"X": a.Version}, Schemas: []*SchemaMetadata{a, b, a}}
			}
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, data)
			loaded := NewRegistry()
			loaded.StoragePath = path
			if err := loaded.LoadFromFile(path); err != nil {
				t.Fatal(err)
			}
			if len(loaded.List("X")) != 2 {
				t.Fatal("legacy duplicate version not normalized")
			}
			again := registerRaw(t, loaded, "X", "json", `{"label":"x","id":1}`, PolicyNone)
			if again.Version != a.Version {
				t.Fatal("semantic JSON hash changed with object key order")
			}
			if err := loaded.Activate("X", b.Version); err != nil {
				t.Fatal(err)
			}
			same := registerRaw(t, loaded, "X", "json", `{"id":1,"label":"x"}`, PolicyNone)
			if same.Version != a.Version || len(loaded.List("X")) != 2 || !same.Active {
				t.Fatal("historical re-registration duplicated version")
			}
			var doc persistedRegistry
			if err := json.Unmarshal(readFile(t, path), &doc); err != nil || doc.FormatVersion != StorageFormatVersion || doc.Checksum == "" {
				t.Fatal("legacy snapshot not upgraded on write")
			}
			if err := loaded.LoadFromFile(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRegistryMetadataIsDetached(t *testing.T) {
	r := NewRegistry()
	raw := []byte(`{"id":1}`)
	root, err := rebuildRoot(&SchemaMetadata{Format: "json", RawContent: raw})
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Register("X", "json", raw, root)
	if err != nil {
		t.Fatal(err)
	}
	root.Children[0].Key = "changed"
	raw[0] = '!'
	m.RawContent[0] = '!'
	m.Root.Children[0].Key = "changed"
	m.Active = false
	current, ok := r.GetActive("X")
	if !ok || !current.Active || current.Root.Children[0].Key != "id" || !reflect.DeepEqual(current.RawContent, []byte(`{"id":1}`)) {
		t.Fatal("caller mutated registry state")
	}
}
