package sentryingest

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// ErrEncoding is an unsupported Content-Encoding.
var ErrEncoding = errors.New("unsupported content encoding")

// zstdMaxWindow is the largest window RFC 9659 allows for this encoding.
const zstdMaxWindow = 8 << 20

// maxKeylessWindow caps the window of a body whose sender is not known yet.
const maxKeylessWindow = 8 << 20

// decodeBody reads the request body, undoing Content-Encoding. Both the
// compressed and the decompressed size are capped at max (ErrTooLarge), and
// decompression stops as soon as the cap is passed, so a body costs about max
// bytes of memory whatever it would expand to.
func decodeBody(r *http.Request, max int64) ([]byte, error) {
	return decodeBodyCaps(r, max, max, nil)
}

// decodeBodyCaps is decodeBody with separate caps on the compressed and the
// decompressed size. The lease (nil = unlimited) covers the memory in use; on
// return it holds what the returned body occupies. After an error the caller
// closes the lease.
func decodeBodyCaps(r *http.Request, maxCompressed, max int64, lease *bodyLease) ([]byte, error) {
	raw, err := readBody(r.Body, nil, maxCompressed, lease)
	if err != nil {
		return nil, err
	}
	return decodeBytes(raw, contentEncoding(r), max, lease)
}

// contentEncoding returns the request's normalised encoding, empty for a body
// that is sent as it is.
func contentEncoding(r *http.Request) string {
	switch e := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); e {
	case "utf-8", "utf8", "identity":
		return ""
	case "x-gzip":
		return "gzip"
	default:
		return e
	}
}

// decodeBytes decodes a whole body that is already in memory. No decoder ever
// waits for the network, so its window is held for a short time only.
func decodeBytes(raw []byte, encoding string, max int64, lease *bodyLease) ([]byte, error) {
	if encoding == "" {
		return raw, nil
	}
	defer lease.startDecoding()()
	cost := decoderCost(raw, encoding)
	if err := lease.reserve(cost); err != nil {
		return nil, err
	}
	reader, err := newDecoder(raw, encoding)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	out, err := readBody(reader, nil, max, lease)
	if err != nil {
		return nil, decodeFailure(err)
	}
	lease.release(cost + int64(cap(raw)))
	return out, nil
}

// decodeFailure maps an error from reading a decoder.
func decodeFailure(err error) error {
	switch {
	case errors.Is(err, errBodyBudget):
		return err
	case errors.Is(err, ErrTooLarge), errors.Is(err, zstd.ErrDecoderSizeExceeded):
		return ErrTooLarge
	}
	return fmt.Errorf("%w: decompress: %v", ErrMalformed, err)
}

// newDecoder returns the decoder for raw, or for the first part of a body.
func newDecoder(raw []byte, encoding string) (io.ReadCloser, error) {
	src := bytes.NewReader(raw)
	switch encoding {
	case "":
		return io.NopCloser(src), nil
	case "gzip":
		zr, err := gzip.NewReader(src)
		if err != nil {
			return nil, fmt.Errorf("%w: gzip: %v", ErrMalformed, err)
		}
		return zr, nil
	case "deflate":
		// HTTP deflate is zlib-wrapped, but some senders emit raw deflate.
		if len(raw) >= 2 && raw[0]&0x0f == 8 && (uint16(raw[0])<<8|uint16(raw[1]))%31 == 0 {
			zr, err := zlib.NewReader(src)
			if err != nil {
				return nil, fmt.Errorf("%w: deflate: %v", ErrMalformed, err)
			}
			return zr, nil
		}
		return flate.NewReader(src), nil
	case "br":
		return io.NopCloser(brotli.NewReader(src)), nil
	case "zstd":
		window, _ := scanZstd(raw)
		if window > zstdMaxWindow {
			return nil, ErrTooLarge
		}
		// The decoder allocates its history when a frame needs more than it
		// has. An empty frame with the largest window goes first, so that
		// happens once however many frames follow.
		descriptor, size := zstdHistory(window)
		first := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, descriptor, 1, 0, 0}
		zr, err := zstd.NewReader(io.MultiReader(bytes.NewReader(first), src),
			zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(size)), zstd.WithDecoderMaxWindow(uint64(size)))
		if err != nil {
			return nil, fmt.Errorf("%w: zstd: %v", ErrMalformed, err)
		}
		return zr.IOReadCloser(), nil
	}
	return nil, fmt.Errorf("%w: %q", ErrEncoding, encoding)
}

// decoderCost is an upper bound on what a decoder holds besides its input and
// output. Windows it has grown out of count as held, because the collector may
// not have run yet. Only small block buffers and tables may be replaced beyond
// that, in proportion to the data that passes through.
func decoderCost(raw []byte, encoding string) int64 {
	switch encoding {
	case "gzip", "deflate":
		return 64 << 10
	case "br":
		// The ring buffer doubles up to the window, which adds up to less than
		// twice the window. Prefix codes take up to 2.7 MiB: 256 tables of 630,
		// 1080 and 920 entries of 4 bytes.
		return 2*brotliWindow(raw) + 4<<20
	case "zstd":
		// The history is twice the window below 2 MiB and 1 MiB more than the
		// window from there on. Blocks are at most 128 KiB, and need a few
		// buffers of that size.
		window, _ := scanZstd(raw)
		_, size := zstdHistory(min(window, zstdMaxWindow))
		return size + min(size, 1<<20) + 1<<20
	}
	return 0
}

// zstdHistory returns the smallest window that makes the decoder allocate a
// history large enough for every window up to the given one, and its
// descriptor (RFC 8878, section 3.1.1.1.2). Just under 2 MiB the history is
// larger than for a window of 2 to 3 MiB, so that range uses 3 MiB.
func zstdHistory(window uint64) (descriptor byte, size int64) {
	if window >= 2<<20-1 {
		window = max(window, 3<<20)
	}
	for ; ; descriptor++ {
		base := int64(1) << (10 + descriptor>>3)
		if size = base + base/8*int64(descriptor&7); size >= int64(window) {
			return descriptor, size
		}
	}
}

// brotliWindow reads the window size from the first bits of a brotli stream
// (RFC 7932, section 9.1).
func brotliWindow(raw []byte) int64 {
	if len(raw) == 0 {
		return 0
	}
	b := raw[0]
	if b&1 == 0 {
		return 1 << 16
	}
	if n := b >> 1 & 7; n != 0 {
		return 1 << (17 + n)
	}
	switch n := b >> 4 & 7; n {
	case 0:
		return 1 << 17
	case 1:
		return 0 // not a valid stream; the decoder refuses it
	default:
		return 1 << (8 + n)
	}
}

// scanZstd walks the frame and block headers in raw without decoding them. It
// returns the largest window declared and where the first data frame ends.
func scanZstd(raw []byte) (window uint64, firstEnd int) {
	total := len(raw)
	firstEnd = total
	for found := false; len(raw) > 0; {
		var h zstd.Header
		rest, err := h.DecodeAndStrip(raw)
		if err != nil {
			break
		}
		if h.Skippable {
			if uint64(len(rest)) < uint64(h.SkippableSize) {
				break
			}
			raw = rest[h.SkippableSize:]
			continue
		}
		if h.SingleSegment {
			h.WindowSize = h.FrameContentSize
		}
		window = max(window, h.WindowSize)
		if raw = skipZstdBlocks(rest); h.HasCheckSum {
			raw = raw[min(4, len(raw)):]
		}
		if !found {
			found, firstEnd = true, total-len(raw)
		}
	}
	return window, firstEnd
}

// skipZstdBlocks returns what follows a frame's last block, or nil when the
// data ends first.
func skipZstdBlocks(raw []byte) []byte {
	for len(raw) >= 3 {
		h := uint32(raw[0]) | uint32(raw[1])<<8 | uint32(raw[2])<<16
		size := int(h >> 3)
		if h>>1&3 == 1 { // a repeated byte
			size = 1
		}
		if raw = raw[3:]; size > len(raw) {
			return nil
		}
		raw = raw[size:]
		if h&1 != 0 {
			return raw
		}
	}
	return nil
}

// peekLine reads r up to its first newline and returns the line without it. A
// line longer than max is ErrTooLarge. When r ends or fails first, the bytes
// so far come back with r's error.
func peekLine(r io.Reader, max int) ([]byte, error) {
	buf := make([]byte, max+1)
	n, empty := 0, 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		if i := bytes.IndexByte(buf[n:n+m], '\n'); i >= 0 {
			return buf[:n+i], nil
		}
		n += m
		if err != nil {
			if n > max {
				return nil, ErrTooLarge
			}
			return buf[:n], err
		}
		if m > 0 {
			empty = 0
		} else if empty++; empty >= 100 {
			return nil, io.ErrNoProgress
		}
	}
	return nil, ErrTooLarge
}

// decodeHeader parses the envelope header line out of the first part of a
// body. whole says prefix is all of the body; if it is not and holds no full
// header line, the line is too long. Of a zstd body only the first data frame
// is looked at. Windows over maxKeylessWindow are ErrTooLarge.
func decodeHeader(prefix []byte, whole bool, encoding string, lease *bodyLease) (EnvelopeHeader, error) {
	switch encoding {
	case "zstd":
		if _, end := scanZstd(prefix); end < len(prefix) {
			prefix, whole = prefix[:end], false
		}
	case "br":
		if brotliWindow(prefix) > maxKeylessWindow {
			return EnvelopeHeader{}, ErrTooLarge
		}
	}
	cost := decoderCost(prefix, encoding) + MaxHeaderLine + 1
	if err := lease.reserve(cost); err != nil {
		return EnvelopeHeader{}, err
	}
	defer lease.release(cost)
	reader, err := newDecoder(prefix, encoding)
	if err != nil {
		return EnvelopeHeader{}, err
	}
	defer reader.Close()
	line, err := peekLine(reader, MaxHeaderLine)
	switch {
	case err == nil:
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		if !whole {
			return EnvelopeHeader{}, ErrTooLarge
		}
	default:
		return EnvelopeHeader{}, decodeFailure(err)
	}
	return parseHeaderLine(line)
}
