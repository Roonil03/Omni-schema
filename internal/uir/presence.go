package uir

import "encoding/json"

// Presence distinguishes missing vs explicit-null vs present values.
type Presence int

const (
	PresencePresent Presence = iota
	PresenceNull
	PresenceMissing
	PresenceDefaulted
)

func (p Presence) String() string {
	switch p {
	case PresenceNull:
		return "null"
	case PresenceMissing:
		return "missing"
	case PresenceDefaulted:
		return "defaulted"
	default:
		return "present"
	}
}

// FieldCardinality models requiredness independent of the host protocol.
type FieldCardinality int

const (
	CardinalityOptional FieldCardinality = iota
	CardinalityRequired
)

// BytesPolicy is the declared mapping from UIR_Bytes to text protocols.
type BytesPolicy string

const (
	BytesBase64       BytesPolicy = "base64"
	BytesHex          BytesPolicy = "hex"
	BytesReject       BytesPolicy = "reject"
	BytesCustomScalar BytesPolicy = "scalar"
)

// ConversionKind reports how a field value was converted.
type ConversionKind int

const (
	ConversionLossless ConversionKind = iota
	ConversionSafeCoerce
	ConversionLossy
	ConversionUnsupported
)

func (k ConversionKind) String() string {
	switch k {
	case ConversionSafeCoerce:
		return "safe_coercion"
	case ConversionLossy:
		return "lossy"
	case ConversionUnsupported:
		return "unsupported"
	default:
		return "lossless"
	}
}

// ConversionReport is attached to projection/morph results.
type ConversionReport struct {
	Kind    ConversionKind    `json:"kind"`
	Notes   []string          `json:"notes,omitempty"`
	Lossy   bool              `json:"lossy"`
	Fields  []string          `json:"fields,omitempty"`
	Entries []ConversionEntry `json:"entries"`
	Omitted int               `json:"omitted,omitempty"`
}

type ConversionEntry struct {
	Path     string         `json:"path"`
	Kind     ConversionKind `json:"kind"`
	Category string         `json:"category"`
	Detail   string         `json:"detail"`
}

func (k ConversionKind) MarshalJSON() ([]byte, error) { return json.Marshal(k.String()) }

const maxReportEntries = 1024

func (r *ConversionReport) Add(kind ConversionKind, field, note string) {
	r.AddEntry(kind, field, "coercion", note)
}

func (r *ConversionReport) AddEntry(kind ConversionKind, field, category, note string) {
	if r == nil {
		return
	}
	if kind > r.Kind {
		r.Kind = kind
	}
	if kind == ConversionLossy || kind == ConversionUnsupported {
		r.Lossy = true
	}
	if kind == ConversionLossless && note == "" {
		return
	}
	if len(r.Entries) >= maxReportEntries {
		r.Omitted++
		return
	}
	r.Entries = append(r.Entries, ConversionEntry{field, kind, category, note})
	if field != "" {
		r.Fields = append(r.Fields, field)
	}
	if note != "" {
		r.Notes = append(r.Notes, note)
	}
}
