package network

import (
	"bytes"
	"testing"
)

func FuzzReadMessage(f *testing.F) {
	var single, fragmented bytes.Buffer
	writeRawFrame(&single, true, byte(OpText), []byte("hello"), true)
	writeRawFrame(&fragmented, false, byte(OpBinary), []byte("one"), true)
	writeRawFrame(&fragmented, true, byte(OpContinuation), []byte("two"), true)
	f.Add(single.Bytes())
	f.Add(fragmented.Bytes())
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 {
			t.Skip()
		}
		conn, _ := newServerConn(bytes.NewBuffer(raw), new(bytes.Buffer))
		_, data, err := conn.ReadMessage()
		if err == nil && len(data) > MaxMessageSize {
			t.Fatal("read exceeded message size limit")
		}
	})
}
