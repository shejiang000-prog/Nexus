package padding

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestRoundTripSmallLargeAndPassthrough(t *testing.T) {
	var wire bytes.Buffer
	w := NewWriter(&wire)
	chunks := [][]byte{
		bytes.Repeat([]byte("A"), 517),   // typical X25519 ClientHello
		bytes.Repeat([]byte("B"), 1600),  // ML-KEM ClientHello (split across frames)
		[]byte("CCS+Finished"),
		[]byte("GET / HTTP/1.1\r\n\r\n"),
		bytes.Repeat([]byte("C"), 40000), // spans remaining frames + enters raw passthrough
		bytes.Repeat([]byte("D"), 65536), // pure raw passthrough
	}
	var want bytes.Buffer
	for _, c := range chunks {
		n, err := w.Write(c)
		if err != nil || n != len(c) {
			t.Fatalf("Write(%d): %d, %v", len(c), n, err)
		}
		want.Write(c)
	}
	if !w.done {
		t.Fatal("writer did not transition to passthrough")
	}
	overhead := wire.Len() - want.Len()
	if overhead <= 0 || overhead > 2048 {
		t.Fatalf("unexpected per-direction overhead: %d bytes", overhead)
	}

	// Read back using tiny buffer sizes to exercise partial-frame reads.
	r := NewReader(&wire)
	var got bytes.Buffer
	buf := make([]byte, 37)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
	}
	if !r.done {
		t.Fatal("reader did not transition to passthrough")
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("round-trip mismatch: got %d bytes, want %d bytes", got.Len(), want.Len())
	}
}

func TestCleanEOFBeforeEndMarker(t *testing.T) {
	var wire bytes.Buffer
	w := NewWriter(&wire)
	msg := []byte("short single request")
	if _, err := w.Write(msg); err != nil {
		t.Fatal(err)
	}
	if w.done {
		t.Fatal("should still be in framed mode after 1 short write")
	}
	r := NewReader(&wire)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("clean EOF at frame boundary failed: %v", err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("got %q, want %q", got, msg)
	}
}

func TestPaddingIsRandomAndBounded(t *testing.T) {
	const samples = 200
	seenLengths := make(map[int]bool)
	allZeroCount := 0
	for range samples {
		var wire bytes.Buffer
		w := NewWriter(&wire)
		for range DefaultFrames {
			if _, err := w.Write([]byte("hello")); err != nil {
				t.Fatal(err)
			}
		}
		raw := wire.Bytes()
		seenLengths[len(raw)] = true
		overhead := len(raw) - DefaultFrames*5
		if overhead > 2048 {
			t.Fatalf("per-direction overhead %d exceeds 2048", overhead)
		}
		// Inspect frame 0 padding bytes to confirm they are not all zero.
		dataLen := int(binary.BigEndian.Uint16(raw[0:2]))
		padLen := int(binary.BigEndian.Uint16(raw[2:4]))
		pad := raw[HeaderSize+dataLen : HeaderSize+dataLen+padLen]
		if bytes.Equal(pad, make([]byte, len(pad))) {
			allZeroCount++
		}
	}
	if len(seenLengths) < 80 {
		t.Fatalf("insufficient wire length entropy: only %d unique lengths in %d samples", len(seenLengths), samples)
	}
	if allZeroCount > 0 {
		t.Fatalf("found %d all-zero padding blocks", allZeroCount)
	}
}

func TestStrictReaderValidation(t *testing.T) {
	makeFrame := func(dataLen, padLen uint16, payload, pad []byte) []byte {
		var b bytes.Buffer
		var hdr [4]byte
		binary.BigEndian.PutUint16(hdr[0:2], dataLen)
		binary.BigEndian.PutUint16(hdr[2:4], padLen)
		b.Write(hdr[:])
		b.Write(payload)
		b.Write(pad)
		return b.Bytes()
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{"truncated header 1B", []byte{0x00}},
		{"truncated header 3B", []byte{0x00, 0x05, 0x00}},
		{"zero data nonzero pad", makeFrame(0, 10, nil, make([]byte, 10))},
		{"data exceeds MaxDataLen", makeFrame(MaxDataLen+1, 0, nil, nil)},
		{"pad exceeds MaxPadLen", makeFrame(1, MaxPadLen+1, []byte{'x'}, nil)},
		{"truncated payload", makeFrame(10, 4, []byte("short"), nil)},
		{"truncated padding", makeFrame(5, 10, []byte("hello"), []byte("123"))},
		{"too many frames without END", func() []byte {
			var b bytes.Buffer
			for range MaxFrames + 1 {
				b.Write(makeFrame(1, 1, []byte{'a'}, []byte{'p'}))
			}
			return b.Bytes()
		}()},
		{"total padding exceeds MaxTotalPad", func() []byte {
			var b bytes.Buffer
			for range 5 {
				b.Write(makeFrame(1, MaxPadLen, []byte{'a'}, make([]byte, MaxPadLen)))
			}
			return b.Bytes()
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewReader(bytes.NewReader(tc.raw))
			_, err := io.ReadAll(r)
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("expected ErrProtocol, got %v", err)
			}
		})
	}
}
