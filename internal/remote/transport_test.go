package remote

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

type shortWriter struct{ bytes.Buffer }

func (w *shortWriter) Write(b []byte) (int, error) {
	if len(b) > 2 {
		b = b[:2]
	}
	return w.Buffer.Write(b)
}
func TestFrameBoundsAndPartial(t *testing.T) {
	var b shortWriter
	want := struct{ Version int }{Version}
	if e := WriteFrame(&b, want); e != nil {
		t.Fatal(e)
	}
	var got struct{ Version int }
	if e := ReadFrame(&b, &got); e != nil || got != want {
		t.Fatal(got, e)
	}
	for _, data := range [][]byte{{0, 0}, {0, 0, 0, 5, '{'}, {0, 0, 0, 0}} {
		if ReadFrame(bytes.NewReader(data), &got) == nil {
			t.Fatal("accepted partial frame")
		}
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], MaxFrame+1)
	if ReadFrame(bytes.NewReader(h[:]), &got) == nil {
		t.Fatal("oversize accepted")
	}
	var raw bytes.Buffer
	WriteFrame(&raw, map[string]int{"unknown": 1})
	if ReadFrame(&raw, &got) == nil {
		t.Fatal("unknown field")
	}
	if e := ReadFrame(bytes.NewReader(nil), &got); e != io.EOF {
		t.Fatal(e)
	}
}
