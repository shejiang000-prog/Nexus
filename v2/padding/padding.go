// Package padding frames the opening writes of a Nexus V2 TCP tunnel with
// random-length padding to break outer-vs-inner TLS record length correlation,
// then switches permanently to zero-overhead raw passthrough.
package padding

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	mathrand "math/rand/v2"
)

const (
	// Header carries TCP tunnel padding capability and direction flags inside TLS.
	Header = "Nexus-Pad"

	// Client TCP CONNECT request values.
	ReqDown = "r1"  // client decodes downlink padding v1; uplink is raw
	ReqBoth = "rw1" // client decodes downlink padding v1 and writes padded uplink v1

	// Server authenticated response values.
	RespCap  = "1"  // server supports padding v1; this response body is not padded
	RespDown = "w1" // server supports padding v1 and writes padded downlink v1

	// Wire and safety limits per direction.
	HeaderSize    = 4
	MaxDataLen    = 16384 // 16 KiB max payload per padded frame
	MaxPadLen     = 1024  // 1 KiB max random padding per frame
	MaxFrames     = 16    // max framed records accepted before END marker
	MaxTotalPad   = 4096  // max cumulative padding bytes accepted per direction
	DefaultFrames = 6     // frames emitted by sender before END marker

	splitThreshold = 1024
	splitMinChunk  = 384
	splitRange     = 513 // split chunk in [384, 896]
	splitMinTail   = 128
)

// ErrProtocol indicates a malformed, truncated, or limit-exceeding padding stream.
var ErrProtocol = errors.New("invalid padding frame")

type padRange struct {
	min, max int
}

// Per-frame padding ranges for the opening DefaultFrames writes.
// Worst-case padding per direction: 512 + 448 + 4*240 = 1920 bytes.
// Including 6*4 + 4 = 28 bytes of headers, worst-case overhead is 1948 bytes
// per direction (3896 bytes combined < 4 KiB).
var frameRanges = [DefaultFrames]padRange{
	{32, 512},
	{32, 448},
	{16, 240},
	{16, 240},
	{16, 240},
	{16, 240},
}

// Writer wraps an io.Writer to emit DefaultFrames padded frames followed by a
// 4-byte END marker (0x00000000), after which all writes pass through verbatim.
type Writer struct {
	dst    io.Writer
	rng    *mathrand.ChaCha8
	frames int
	done   bool
	buf    []byte
}

// NewWriter creates a padded stream writer seeded from crypto/rand.
func NewWriter(dst io.Writer) *Writer {
	var seed [32]byte
	_, _ = rand.Read(seed[:])
	return &Writer{
		dst: dst,
		rng: mathrand.NewChaCha8(seed),
	}
}

// Write encodes opening writes into padded frames and switches to raw
// passthrough once DefaultFrames frames and the END marker have been emitted.
func (w *Writer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.done {
		return w.dst.Write(p)
	}
	written := 0
	for len(p) > 0 && !w.done {
		chunk := len(p)
		if chunk > MaxDataLen {
			chunk = MaxDataLen
		}
		// Split large opening writes (e.g. ML-KEM ClientHello or coalesced
		// ServerHello+Certificate) into randomly sized frames so even the first
		// outer record length is decoupled from the inner handshake record.
		if w.frames < DefaultFrames-1 && chunk > splitThreshold {
			cut := splitMinChunk + int(w.rng.Uint64()%splitRange)
			if chunk-cut >= splitMinTail {
				chunk = cut
			}
		}
		pr := frameRanges[w.frames]
		padLen := pr.min + int(w.rng.Uint64()%uint64(pr.max-pr.min+1))
		isLast := w.frames+1 == DefaultFrames
		total := HeaderSize + chunk + padLen
		if isLast {
			total += HeaderSize // coalesce 4-byte END marker into the last frame
		}
		if cap(w.buf) < total {
			w.buf = make([]byte, total)
		} else {
			w.buf = w.buf[:total]
		}
		binary.BigEndian.PutUint16(w.buf[0:2], uint16(chunk))
		binary.BigEndian.PutUint16(w.buf[2:4], uint16(padLen))
		copy(w.buf[HeaderSize:HeaderSize+chunk], p[:chunk])
		fillRandom(w.rng, w.buf[HeaderSize+chunk:HeaderSize+chunk+padLen])
		if isLast {
			copy(w.buf[total-HeaderSize:total], []byte{0, 0, 0, 0})
		}
		if _, err := w.dst.Write(w.buf); err != nil {
			return written, err
		}
		written += chunk
		p = p[chunk:]
		w.frames++
		if isLast {
			w.done = true
			w.buf = nil // release temporary buffer once in passthrough mode
		}
	}
	if len(p) > 0 {
		n, err := w.dst.Write(p)
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

func fillRandom(rng *mathrand.ChaCha8, b []byte) {
	_, _ = rng.Read(b)
}

// Reader decodes opening padded frames from an io.Reader, strictly enforcing
// frame size, padding size, cumulative padding, and frame count limits, and
// switches to zero-overhead raw passthrough upon reading the END marker.
type Reader struct {
	src      io.Reader
	scratch  []byte // allocated only during framed phase; released once passthrough drains
	buf      []byte // unconsumed bytes inside scratch
	srcEOF   bool
	srcErr   error
	done     bool
	dataLeft int
	padLeft  int
	frames   int
	totalPad int
	err      error
}

// NewReader creates a padded stream reader.
func NewReader(src io.Reader) *Reader {
	return &Reader{src: src}
}

func (r *Reader) fail(err error) (int, error) {
	r.err = err
	r.buf = nil
	r.scratch = nil
	return 0, err
}

func (r *Reader) fill() error {
	if r.srcErr != nil {
		err := r.srcErr
		r.srcErr = nil
		return err
	}
	if r.srcEOF {
		return io.EOF
	}
	if r.scratch == nil {
		r.scratch = make([]byte, 8192)
	}
	if len(r.buf) > 0 {
		copy(r.scratch, r.buf)
	}
	keep := len(r.buf)
	n, err := r.src.Read(r.scratch[keep:])
	r.buf = r.scratch[:keep+n]
	if n > 0 {
		if errors.Is(err, io.EOF) {
			r.srcEOF = true
			return nil
		}
		if err != nil {
			r.srcErr = err
		}
		return nil
	}
	if errors.Is(err, io.EOF) {
		r.srcEOF = true
		return io.EOF
	}
	return err
}

// Read returns decoded application bytes. Clean EOF is allowed only at exact
// frame boundaries or after switching to passthrough mode. Multiple complete
// frames already buffered from src are coalesced into a single Read call so
// framing does not split back-to-back writes across syscalls.
func (r *Reader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.done {
		if len(r.buf) > 0 {
			n := copy(p, r.buf)
			r.buf = r.buf[n:]
			if len(r.buf) == 0 {
				r.buf = nil
				r.scratch = nil
			}
			return n, nil
		}
		if r.srcErr != nil {
			err := r.srcErr
			r.srcErr = nil
			return 0, err
		}
		if r.srcEOF {
			return 0, io.EOF
		}
		return r.src.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}

	totalOut := 0
	for totalOut < len(p) {
		if r.dataLeft > 0 {
			if len(r.buf) == 0 {
				if totalOut > 0 {
					break
				}
				if err := r.fill(); err != nil {
					if errors.Is(err, io.EOF) {
						return r.fail(ErrProtocol)
					}
					return r.fail(err)
				}
			}
			n := copy(p[totalOut:], r.buf[:min(len(r.buf), r.dataLeft)])
			r.buf = r.buf[n:]
			r.dataLeft -= n
			totalOut += n
			continue
		}
		if r.padLeft > 0 {
			if len(r.buf) == 0 {
				if totalOut > 0 {
					break
				}
				if err := r.fill(); err != nil {
					if errors.Is(err, io.EOF) {
						return r.fail(ErrProtocol)
					}
					return r.fail(err)
				}
			}
			skip := min(len(r.buf), r.padLeft)
			r.buf = r.buf[skip:]
			r.padLeft -= skip
			continue
		}
		if r.done {
			if len(r.buf) > 0 {
				n := copy(p[totalOut:], r.buf)
				r.buf = r.buf[n:]
				totalOut += n
			}
			if len(r.buf) == 0 {
				r.buf = nil
				r.scratch = nil
			}
			break
		}
		// At exact frame boundary: need HeaderSize bytes.
		if len(r.buf) < HeaderSize {
			if totalOut > 0 {
				break
			}
			if err := r.fill(); err != nil {
				if errors.Is(err, io.EOF) {
					if len(r.buf) == 0 {
						r.scratch = nil
						return 0, io.EOF
					}
					return r.fail(ErrProtocol)
				}
				return r.fail(err)
			}
			continue
		}
		dataLen := int(binary.BigEndian.Uint16(r.buf[0:2]))
		padLen := int(binary.BigEndian.Uint16(r.buf[2:4]))
		r.buf = r.buf[HeaderSize:]
		if dataLen == 0 && padLen == 0 {
			r.done = true
			continue
		}
		if dataLen == 0 || dataLen > MaxDataLen || padLen > MaxPadLen {
			return r.fail(ErrProtocol)
		}
		r.frames++
		if r.frames > MaxFrames {
			return r.fail(ErrProtocol)
		}
		r.totalPad += padLen
		if r.totalPad > MaxTotalPad {
			return r.fail(ErrProtocol)
		}
		r.dataLeft = dataLen
		r.padLeft = padLen
	}
	if totalOut == 0 && r.done {
		if r.srcErr != nil {
			err := r.srcErr
			r.srcErr = nil
			return 0, err
		}
		if r.srcEOF {
			return 0, io.EOF
		}
		return r.src.Read(p)
	}
	return totalOut, nil
}
