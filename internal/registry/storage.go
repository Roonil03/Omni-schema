package registry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"omni-schema/internal/codec"
)

type persistedRegistry struct {
	FormatVersion int               `json:"format_version"`
	Active        map[string]string `json:"active"`
	Schemas       []*SchemaMetadata `json:"schemas"`
	Checksum      string            `json:"checksum,omitempty"`
}

func (doc persistedRegistry) checksum() (string, error) {
	doc.Checksum = ""
	data, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (r *Registry) ensureWritableLocked() error {
	if r.loadFailed {
		return fmt.Errorf("registry load failed; restore a valid snapshot and reload before mutating")
	}
	if r.StoragePath != "" && !r.loaded {
		// Allow a freshly configured registry to create a new file, but
		// never overwrite an existing or interrupted snapshot without loading.
		if _, err := os.Stat(r.StoragePath); err == nil {
			return fmt.Errorf("registry storage exists; load before mutating")
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := checkOrphanedSnapshot(r.StoragePath); err != nil {
			return err
		}
		for _, versions := range r.schemas {
			for _, meta := range versions {
				if err := validateReconstruction(meta); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *Registry) commitLocked(next registryState) error {
	if r.StoragePath != "" {
		if err := saveState(r.StoragePath, next); err != nil {
			return fmt.Errorf("persistence failed; registry unchanged: %w", err)
		}
		r.loaded = true
	}
	r.registryState = next
	return nil
}

// SaveToFile writes a consistent snapshot (for example, an offline backup).
// It does not change StoragePath.
func (r *Registry) SaveToFile(filename string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loadFailed {
		return fmt.Errorf("registry load failed; refusing to write a snapshot")
	}
	if filename == r.StoragePath {
		if err := r.ensureWritableLocked(); err != nil {
			return err
		}
	}
	for _, versions := range r.schemas {
		for _, meta := range versions {
			if err := validateReconstruction(meta); err != nil {
				return err
			}
		}
	}
	if err := saveState(filename, r.registryState); err != nil {
		return err
	}
	if filename == r.StoragePath {
		r.loaded = true
	}
	return nil
}

func saveState(filename string, state registryState) error {
	all := make([]*SchemaMetadata, 0)
	names := make([]string, 0, len(state.schemas))
	for name := range state.schemas {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		all = append(all, state.schemas[name]...)
	}
	doc := persistedRegistry{FormatVersion: StorageFormatVersion, Active: state.active, Schemas: all}
	var err error
	doc.Checksum, err = doc.checksum()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}

	// Unique same-directory temporary files avoid stale-name collisions and
	// permit rename without a cross-filesystem copy. Commit is replacement of
	// the primary file; no errors can be returned after that point.
	dir := filepath.Dir(filename)
	tmp, err := os.CreateTemp(dir, filepath.Base(filename)+".tmp-*")
	if err != nil {
		return err
	}
	tempName := tmp.Name()
	defer os.Remove(tempName)
	defer tmp.Close()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, filename); err != nil {
		return err
	}
	// Best effort: some OS/filesystem combinations do not support syncing a
	// directory, and failure after rename cannot undo a committed snapshot.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func checkOrphanedSnapshot(filename string) error {
	entries, err := os.ReadDir(filepath.Dir(filename))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	prefix := filepath.Base(filename) + ".tmp"
	for _, entry := range entries {
		if entry.Name() == prefix || strings.HasPrefix(entry.Name(), prefix+"-") {
			return fmt.Errorf("primary registry file is missing but an uncommitted temporary snapshot exists; inspect and restore from backup")
		}
	}
	return nil
}

// LoadFromFile validates and reconstructs the entire snapshot before publishing
// it. A failed load preserves previously loaded data, disables readiness and
// blocks writes until a successful reload.
func (r *Registry) LoadFromFile(filename string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next, err := loadState(filename)
	if err != nil {
		r.loadFailed = true
		return err
	}
	r.registryState = next
	r.loaded = true
	r.loadFailed = false
	return nil
}

func loadState(filename string) (registryState, error) {
	next := emptyState()
	data, err := os.ReadFile(filename)
	if os.IsNotExist(err) {
		return next, checkOrphanedSnapshot(filename)
	}
	if err != nil {
		return next, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return next, fmt.Errorf("empty registry snapshot")
	}
	var doc persistedRegistry
	if trimmed[0] == '[' {
		// The original v1 format was an array, with the last registered
		// version implicitly active.
		if err := json.Unmarshal(data, &doc.Schemas); err != nil {
			return next, fmt.Errorf("invalid legacy registry snapshot: %w", err)
		}
		doc.FormatVersion = 1
		doc.Active = make(map[string]string)
		for _, meta := range doc.Schemas {
			if meta == nil {
				return next, fmt.Errorf("null schema metadata")
			}
			doc.Active[meta.Name] = meta.Version
		}
	} else {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return next, fmt.Errorf("invalid registry snapshot: %w", err)
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return next, fmt.Errorf("invalid registry snapshot: %w", err)
		}
		if doc.FormatVersion != 2 && doc.FormatVersion != StorageFormatVersion {
			return next, fmt.Errorf("unsupported registry storage format_version %d", doc.FormatVersion)
		}
		// Earlier releases saved empty registries with schemas:null.
		if doc.FormatVersion == StorageFormatVersion {
			if doc.Schemas == nil || doc.Active == nil {
				return next, fmt.Errorf("incomplete registry snapshot")
			}
			expected, err := doc.checksum()
			if err != nil || doc.Checksum != expected {
				return next, fmt.Errorf("registry snapshot checksum mismatch")
			}
		} else if doc.Active == nil || fields["schemas"] == nil {
			return next, fmt.Errorf("incomplete version 2 registry snapshot: missing active map or schemas")
		}
	}
	for _, meta := range doc.Schemas {
		if meta == nil || meta.Name == "" || meta.Version == "" || meta.Format == "" || len(meta.RawContent) == 0 {
			return next, fmt.Errorf("incomplete schema metadata in registry snapshot")
		}
		meta.Format = codec.NormalizeFormat(meta.Format)
		meta.Tenant = tenantForName(meta.Name)
		meta.Root, err = rebuildRoot(meta)
		if err != nil || meta.Root == nil {
			return next, fmt.Errorf("schema %s@%s reconstruction failed: %v", meta.Name, meta.Version, err)
		}
		if duplicate := findVersion(next, meta.Name, meta.Version); duplicate != nil {
			// v1/v2 could append the same version ID when re-registering a
			// historical schema. Normalize identical versions on migration.
			if doc.FormatVersion == StorageFormatVersion || duplicate.Format != meta.Format {
				return next, fmt.Errorf("duplicate schema version %s@%s", meta.Name, meta.Version)
			}
			a, err := semanticHash(meta.Format, duplicate.Root)
			if err != nil {
				return next, err
			}
			b, err := semanticHash(meta.Format, meta.Root)
			if err != nil || a != b {
				return next, fmt.Errorf("conflicting duplicate schema version %s@%s", meta.Name, meta.Version)
			}
			// The last legacy record carries the latest flags.
			*duplicate = *meta
			continue
		}
		next.schemas[meta.Name] = append(next.schemas[meta.Name], meta)
	}
	for name, version := range doc.Active {
		if findVersion(next, name, version) == nil {
			return next, fmt.Errorf("active schema %s@%s does not exist", name, version)
		}
		next.active[name] = version
	}
	for name, versions := range next.schemas {
		version, ok := next.active[name]
		if !ok {
			return next, fmt.Errorf("no active version for schema %s", name)
		}
		for _, meta := range versions {
			wantActive := meta.Version == version
			if doc.FormatVersion == StorageFormatVersion && meta.Active != wantActive {
				return next, fmt.Errorf("inconsistent active flag for schema %s@%s", name, meta.Version)
			}
			meta.Active = wantActive
		}
	}
	return next, nil
}
