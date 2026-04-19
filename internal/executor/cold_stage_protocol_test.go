package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"testing"
	"time"
)

func TestColdStageReaderBoundsAndPartialFrames(t *testing.T) {
	var valid bytes.Buffer
	if err := WriteFrame(&valid, coldStage{Stage: "decoded", Nanos: 7}); err != nil {
		t.Fatal(err)
	}
	frame := append([]byte(nil), valid.Bytes()...)
	for _, cut := range []int{0, 2, 4, len(frame) - 1} {
		if _, err := readColdStage(bytes.NewReader(frame[:cut]), "decoded"); err == nil {
			t.Fatal("truncated milestone accepted", cut)
		}
	}
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], 257)
	if _, err := readColdStage(bytes.NewReader(size[:]), "decoded"); err == nil {
		t.Fatal("oversized milestone accepted")
	}
	for _, event := range []coldStage{{Stage: "untrusted arbitrary data"}, {Stage: "decoded", Nanos: -1}} {
		var data bytes.Buffer
		WriteFrame(&data, event)
		if _, err := readColdStage(&data, "decoded"); err == nil {
			t.Fatal("invalid milestone accepted")
		}
	}
	if stage, err := readColdStage(bytes.NewReader(frame), "decoded"); err != nil || stage.Nanos != 7 {
		t.Fatal(stage, err)
	}
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := readColdStage(reader, "decoded")
		done <- err
	}()
	if _, err := writer.Write(frame[:6]); err != nil {
		t.Fatal(err)
	}
	reader.Close()
	writer.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("closed partial frame accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("reader did not unblock on owner closure")
	}
}

func TestColdStageHelperNeverInstantiatesAndVerifiesDigest(t *testing.T) {
	// Exports _start and also uses it as a Wasm start function. Instantiation
	// itself would trap, so successful compilation proves neither guest path ran.
	data, err := hex.DecodeString("0061736d0100000001040160000003020100070a01065f737461727400000801000a05010300000b")
	if err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []bool{false, true} {
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		in := Request{ArtifactDigest: digest, Prefetch: true}
		var input, output bytes.Buffer
		WriteFrame(&input, in)
		in.Wasm = append([]byte(nil), data...)
		if corrupt {
			in.Wasm[len(in.Wasm)-1] ^= 1
		}
		WriteFrame(&input, in)
		err := runColdStageHelper(&input, &output)
		if (err != nil) != corrupt {
			t.Fatal("unexpected helper result", corrupt, err)
		}
		want := []string{"reference_miss", "decoded"}
		if !corrupt {
			want = append(want, "verified", "compile_started", "compile_finished")
		}
		for _, stage := range want {
			if _, err := readColdStage(&output, stage); err != nil {
				t.Fatal(stage, err)
			}
		}
		if output.Len() != 0 {
			t.Fatal("unexpected extra milestone")
		}
	}
}

func TestColdStageBudgetRejectsUnreviewedCeilings(t *testing.T) {
	for _, budget := range []time.Duration{0, time.Second, 30 * time.Second} {
		if err := runColdStageHelperBudget(nil, nil, budget); err != ErrFailed {
			t.Fatal("unreviewed ceiling accepted", budget, err)
		}
	}
}
