package executor

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func TestTimedFramesPreservePayloadAndBounds(t *testing.T) {
	input := Request{Wasm: bytes.Repeat([]byte{0, 255, 34, 92}, 1024), Environment: map[string]string{"APP_TEXT": "quoted\"value"}}
	var wire bytes.Buffer
	var write, read FrameTiming
	if err := WriteFrameTimed(&wire, input, &write); err != nil {
		t.Fatal(err)
	}
	wireBytes := wire.Len()
	var output Request
	if err := ReadFrameTimed(&wire, &output, &read); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input.Wasm, output.Wasm) || input.Environment["APP_TEXT"] != output.Environment["APP_TEXT"] || write.Bytes != wireBytes-4 || read.Bytes != write.Bytes {
		t.Fatalf("frame changed: write=%+v read=%+v", write, read)
	}
	for _, size := range []uint32{0, MaxFrame + 1} {
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], size)
		if err := ReadFrame(bytes.NewReader(header[:]), &output); err != ErrFailed {
			t.Fatalf("size=%d error=%v", size, err)
		}
	}
	if err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 2, '{'}), &output); err != io.ErrUnexpectedEOF {
		t.Fatal(err)
	}
	if err := ReadFrame(bytes.NewReader([]byte{0, 0, 0, 1, '!'}), &output); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}
