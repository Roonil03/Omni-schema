package codec

import "errors"

const (
	maxBinaryDecodeDepth = 64
	maxBinaryDecodeNodes = 100_000
	maxBinaryDecodeBytes = 16 << 20
)

var errBinaryDecodeLimit = errors.New("binary decode complexity limit exceeded")

type binaryDecodeBudget struct {
	// nodes also accounts for schema inspection and speculative parsing work.
	// Failed probes consume the same budget as successful decodes.
	nodes    int
	bytes    int
	maxDepth int
}

func newBinaryDecodeBudget() *binaryDecodeBudget {
	return &binaryDecodeBudget{nodes: maxBinaryDecodeNodes, bytes: maxBinaryDecodeBytes, maxDepth: maxBinaryDecodeDepth}
}

func (b *binaryDecodeBudget) visit(depth, nodes int) error {
	if depth < 0 || depth > b.maxDepth || nodes < 0 || nodes > b.nodes {
		return errBinaryDecodeLimit
	}
	b.nodes -= nodes
	return nil
}

func (b *binaryDecodeBudget) copyBytes(count int) error {
	if count < 0 || count > b.bytes {
		return errBinaryDecodeLimit
	}
	b.bytes -= count
	return nil
}
