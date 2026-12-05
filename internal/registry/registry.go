package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"omni-schema/internal/codec"
	"omni-schema/internal/lexer"
	"omni-schema/internal/lower"
	"omni-schema/internal/uir"
)

const StorageFormatVersion = 3

type SchemaMetadata struct {
	Tenant     string    `json:"tenant,omitempty"`
	Name       string    `json:"name"`
	Version    string    `json:"version"`
	Format     string    `json:"format"`
	RawContent []byte    `json:"raw_content"`
	Root       *uir.Node `json:"-"`
	Timestamp  time.Time `json:"timestamp"`
	Deprecated bool      `json:"deprecated,omitempty"`
	Active     bool      `json:"active,omitempty"`
}

type registryState struct {
	schemas map[string][]*SchemaMetadata
	active  map[string]string
}

func emptyState() registryState {
	return registryState{schemas: make(map[string][]*SchemaMetadata), active: make(map[string]string)}
}

func (s registryState) clone() registryState {
	out := emptyState()
	for name, versions := range s.schemas {
		for _, meta := range versions {
			copy := *meta // root/raw bytes are immutable inside the registry
			out.schemas[name] = append(out.schemas[name], &copy)
		}
	}
	for name, version := range s.active {
		out.active[name] = version
	}
	return out
}

type Registry struct {
	mu sync.RWMutex
	registryState
	// StoragePath must be configured before concurrent use of the registry.
	StoragePath string
	loaded      bool
	loadFailed  bool
}

var Default = NewRegistry()

func NewRegistry() *Registry {
	return &Registry{registryState: emptyState()}
}

func (r *Registry) Ready() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !r.loadFailed && (r.loaded || r.StoragePath == "")
}

func Namespaced(tenant, name string) string {
	if tenant == "" {
		tenant = "_"
	}
	return tenant + "/" + name
}

func (r *Registry) Register(name, format string, rawContent []byte, root *uir.Node) (*SchemaMetadata, error) {
	return r.RegisterWithPolicy(name, format, rawContent, root, PolicyNone)
}

func (r *Registry) RegisterWithPolicy(name, format string, rawContent []byte, root *uir.Node, policy CompatibilityPolicy) (*SchemaMetadata, error) {
	if name == "" {
		return nil, fmt.Errorf("schema name cannot be empty")
	}
	if root == nil {
		return nil, fmt.Errorf("schema root cannot be nil")
	}
	policy, err := ParseCompatibilityPolicy(string(policy))
	if err != nil {
		return nil, err
	}
	format = codec.NormalizeFormat(format)
	versionHash, err := semanticHash(format, root)
	if err != nil {
		return nil, err
	}
	meta := &SchemaMetadata{
		Name: name, Version: versionHash, Format: format,
		RawContent: append([]byte(nil), rawContent...), Root: cloneNode(root),
		Timestamp: time.Now(), Active: true, Tenant: tenantForName(name),
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureWritableLocked(); err != nil {
		return nil, err
	}
	if r.StoragePath != "" {
		if err := validateReconstruction(meta); err != nil {
			return nil, err
		}
	}
	// Reuse historical versions, including legacy JSON versions hashed before
	// map child order was canonicalized. Never create duplicate version IDs.
	var existing *SchemaMetadata
	collision := false
	for _, previous := range r.schemas[name] {
		if previous.Format == format {
			h, err := semanticHash(format, previous.Root)
			if err != nil {
				return nil, err
			}
			if h == versionHash {
				// Prefer the active version when a legacy snapshot contains
				// equivalent JSON schemas with different historical hashes.
				if existing == nil || previous.Version == r.active[name] {
					existing = previous
				}
			}
		}
		if previous.Version == versionHash {
			collision = true
		}
	}
	if existing != nil && r.active[name] == existing.Version {
		return copyMetadata(existing), nil
	}
	if err := checkHistory(name, format, root, policy, r.schemas[name]); err != nil {
		return nil, err
	}
	if existing == nil && collision {
		// Keep historical UIR-based IDs while allowing permissive registrations
		// of different formats whose parsed representations are identical.
		hash := sha256.Sum256([]byte(format + "\x00" + versionHash))
		meta.Version = hex.EncodeToString(hash[:])
		if findVersion(r.registryState, name, meta.Version) != nil {
			return nil, fmt.Errorf("schema version hash collision")
		}
	}
	next := r.registryState.clone()
	if existing != nil {
		setActive(next, name, existing.Version)
		meta = findVersion(next, name, existing.Version)
	} else {
		next.schemas[name] = append(next.schemas[name], meta)
		setActive(next, name, meta.Version)
	}
	if err := r.commitLocked(next); err != nil {
		return nil, err
	}
	return copyMetadata(meta), nil
}

func tenantForName(name string) string {
	if i := strings.Index(name, "/"); i >= 0 {
		return name[:i]
	}
	return "_"
}

func findVersion(state registryState, name, version string) *SchemaMetadata {
	for _, v := range state.schemas[name] {
		if v.Version == version {
			return v
		}
	}
	return nil
}

func setActive(state registryState, name, version string) {
	for _, v := range state.schemas[name] {
		v.Active = v.Version == version
	}
	state.active[name] = version
}

func (r *Registry) GetActive(name string) (*SchemaMetadata, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v := findVersion(r.registryState, name, r.active[name])
	return copyMetadata(v), v != nil
}

func (r *Registry) GetVersion(name, version string) (*SchemaMetadata, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v := findVersion(r.registryState, name, version)
	return copyMetadata(v), v != nil
}

func (r *Registry) Activate(name, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureWritableLocked(); err != nil {
		return err
	}
	if findVersion(r.registryState, name, version) == nil {
		return fmt.Errorf("version not found")
	}
	next := r.registryState.clone()
	setActive(next, name, version)
	findVersion(next, name, version).Deprecated = false
	return r.commitLocked(next)
}

func (r *Registry) Deprecate(name, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureWritableLocked(); err != nil {
		return err
	}
	if findVersion(r.registryState, name, version) == nil {
		return fmt.Errorf("version not found")
	}
	next := r.registryState.clone()
	findVersion(next, name, version).Deprecated = true
	return r.commitLocked(next)
}

func (r *Registry) DeleteVersion(name, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureWritableLocked(); err != nil {
		return err
	}
	if findVersion(r.registryState, name, version) == nil {
		return fmt.Errorf("version not found")
	}
	next := r.registryState.clone()
	out := next.schemas[name][:0]
	for _, v := range next.schemas[name] {
		if v.Version != version {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		delete(next.schemas, name)
		delete(next.active, name)
	} else {
		next.schemas[name] = out
		if next.active[name] == version {
			setActive(next, name, out[len(out)-1].Version)
		}
	}
	return r.commitLocked(next)
}

func (r *Registry) List(name string) []*SchemaMetadata {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*SchemaMetadata
	for _, meta := range r.schemas[name] {
		out = append(out, copyMetadata(meta))
	}
	return out
}

func copyMetadata(meta *SchemaMetadata) *SchemaMetadata {
	if meta == nil {
		return nil
	}
	out := *meta
	out.RawContent = append([]byte(nil), meta.RawContent...)
	out.Root = cloneNode(meta.Root)
	return &out
}

func cloneNode(n *uir.Node) *uir.Node {
	if n == nil {
		return nil
	}
	out := n.CloneShallow()
	out.Value = cloneValue(n.Value)
	out.DefaultValue = cloneValue(n.DefaultValue)
	out.TypeExpr = cloneTypeExpr(n.TypeExpr)
	for _, c := range n.Children {
		out.AddChild(cloneNode(c))
	}
	return out
}

func cloneTypeExpr(expr *uir.TypeExpr) *uir.TypeExpr {
	if expr == nil {
		return nil
	}
	return &uir.TypeExpr{Kind: expr.Kind, Name: expr.Name, Of: cloneTypeExpr(expr.Of)}
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case []byte:
		return append([]byte(nil), x...)
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = cloneValue(el)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, el := range x {
			out[k] = cloneValue(el)
		}
		return out
	default:
		return v
	}
}

func semanticHash(format string, root *uir.Node) (string, error) {
	// JSON object order is not significant; ParseJSON iterates Go maps.
	// Array order and declared field order in other formats remain significant.
	if isSampleFormat(format) {
		root = cloneNode(root)
		sortJSONObjects(root)
	}
	data, err := json.Marshal(root)
	if err != nil {
		return "", fmt.Errorf("failed to marshal UIR for semantic hash: %w", err)
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

func sortJSONObjects(n *uir.Node) {
	if n == nil {
		return
	}
	if n.Type == uir.TypeMap {
		sort.SliceStable(n.Children, func(i, j int) bool { return n.Children[i].Key < n.Children[j].Key })
	}
	for _, c := range n.Children {
		sortJSONObjects(c)
	}
}

func Diff(a, b *uir.Node) map[string][]string {
	changes := uir.DiffRecursive(a, b)
	res := map[string][]string{"added": {}, "removed": {}, "changed": {}}
	for _, c := range changes {
		res[c.Kind] = append(res[c.Kind], c.Path)
	}
	for k, paths := range res {
		sort.Strings(paths)
		unique := paths[:0]
		for _, p := range paths {
			if len(unique) == 0 || unique[len(unique)-1] != p {
				unique = append(unique, p)
			}
		}
		res[k] = unique
	}
	return res
}

// Compatibility retains the legacy UIR-only classification. Use
// AssessCompatibility for policy checks with format information.
func Compatibility(oldN, newN *uir.Node) string {
	return uir.CompatibilityClass(oldN, newN)
}

func rebuildRoot(meta *SchemaMetadata) (*uir.Node, error) {
	switch codec.NormalizeFormat(meta.Format) {
	case "graphql":
		l := &lexer.GraphQLLexer{}
		doc, err := l.Parse(string(meta.RawContent))
		if err != nil {
			return nil, err
		}
		return lower.LowerGraphQL(doc), nil
	case "protobuf":
		l := &lexer.ProtoLexer{}
		doc, err := l.Parse(string(meta.RawContent))
		if err != nil {
			return nil, err
		}
		return lower.LowerProtobuf(doc), nil
	case "json", "avro", "odata":
		return lexer.ParseJSON(meta.RawContent)
	case "capnproto":
		l := &lexer.CapnProtoLexer{}
		doc, err := l.Parse(string(meta.RawContent))
		if err != nil {
			return nil, err
		}
		return lower.LowerCapnProto(doc), nil
	default:
		return nil, fmt.Errorf("unsupported persisted schema format %q", meta.Format)
	}
}

func validateReconstruction(meta *SchemaMetadata) error {
	if len(meta.RawContent) == 0 {
		return fmt.Errorf("schema %s@%s raw content is empty", meta.Name, meta.Version)
	}
	root, err := rebuildRoot(meta)
	if err != nil {
		return fmt.Errorf("schema %s@%s reconstruction failed: %w", meta.Name, meta.Version, err)
	}
	if root == nil {
		return fmt.Errorf("schema %s@%s reconstruction produced no UIR", meta.Name, meta.Version)
	}
	expected, err := semanticHash(meta.Format, meta.Root)
	if err != nil {
		return err
	}
	actual, err := semanticHash(meta.Format, root)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("schema %s@%s raw content does not match the supplied UIR", meta.Name, meta.Version)
	}
	return nil
}
