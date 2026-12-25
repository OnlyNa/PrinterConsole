package rfb

import (
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"

	vnc "github.com/kward/go-vnc"
	"github.com/kward/go-vnc/encodings"
)

const (
	encodingCopyRect encodings.Encoding = 1
	encodingZlib     encodings.Encoding = 6

	maxRFBRectPixels     = 16_777_216 // 4096x4096 safety cap
	maxRFBZlibCompressed = 64 << 20   // 64 MiB safety cap
)

// rawPixelsEncoding replaces go-vnc's default RawEncoding (which allocates one
// 32-byte pointer-bearing vnc.Color struct per pixel) with a flat, pointer-free
// RGBA byte slice read directly from the connection stream.
type rawPixelsEncoding struct {
	r   io.Reader
	pix []byte // 4 bytes per pixel in standardPixelFormat (R, G, B, _)
}

func newRawPixelsEncoding(r io.Reader) *rawPixelsEncoding {
	return &rawPixelsEncoding{r: r}
}

func (*rawPixelsEncoding) String() string           { return "FastRaw" }
func (*rawPixelsEncoding) Type() encodings.Encoding { return encodings.Raw }
func (*rawPixelsEncoding) Marshal() ([]byte, error) { return nil, nil }

func (e *rawPixelsEncoding) Read(_ *vnc.ClientConn, rect *vnc.Rectangle) (vnc.Encoding, error) {
	area := int(rect.Width) * int(rect.Height)
	if area < 0 || area > maxRFBRectPixels {
		return nil, fmt.Errorf("rfb raw rectangle area %d exceeds limit", area)
	}
	if area == 0 {
		return &rawPixelsEncoding{}, nil
	}
	pix := make([]byte, area*4)
	if _, err := io.ReadFull(e.r, pix); err != nil {
		return nil, fmt.Errorf("read rfb raw rectangle: %w", err)
	}
	return &rawPixelsEncoding{pix: pix}, nil
}

// copyRectEncoding implements RFC 6143 §7.7.2 CopyRect encoding.
type copyRectEncoding struct {
	r    io.Reader
	srcX uint16
	srcY uint16
}

func newCopyRectEncoding(r io.Reader) *copyRectEncoding {
	return &copyRectEncoding{r: r}
}

func (*copyRectEncoding) String() string           { return "CopyRect" }
func (*copyRectEncoding) Type() encodings.Encoding { return encodingCopyRect }
func (*copyRectEncoding) Marshal() ([]byte, error) { return nil, nil }

func (e *copyRectEncoding) Read(_ *vnc.ClientConn, _ *vnc.Rectangle) (vnc.Encoding, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(e.r, hdr[:]); err != nil {
		return nil, fmt.Errorf("read rfb copyrect: %w", err)
	}
	return &copyRectEncoding{
		srcX: binary.BigEndian.Uint16(hdr[0:2]),
		srcY: binary.BigEndian.Uint16(hdr[2:4]),
	}, nil
}

// zlibChunkReader exposes exactly one RFB Zlib rectangle's compressed bytes to a
// persistent zlib.Reader while implementing io.ByteReader so compress/flate never
// wraps it in an extra bufio.Reader that could over-read past the rectangle boundary.
type zlibChunkReader struct {
	buf []byte
	off int
}

func (r *zlibChunkReader) reset(b []byte) {
	r.buf = b
	r.off = 0
}

func (r *zlibChunkReader) Read(p []byte) (int, error) {
	if r.off >= len(r.buf) {
		return 0, io.EOF
	}
	n := copy(p, r.buf[r.off:])
	r.off += n
	return n, nil
}

func (r *zlibChunkReader) ReadByte() (byte, error) {
	if r.off >= len(r.buf) {
		return 0, io.EOF
	}
	b := r.buf[r.off]
	r.off++
	return b, nil
}

// zlibPixelsEncoding implements RFB Zlib encoding (type 6), maintaining one
// persistent zlib decompression stream per connection and decoding straight
// into a pointer-free byte slice.
type zlibPixelsEncoding struct {
	r       io.Reader
	chunk   zlibChunkReader
	zr      io.ReadCloser
	compBuf []byte
}

func newZlibPixelsEncoding(r io.Reader) *zlibPixelsEncoding {
	return &zlibPixelsEncoding{r: r}
}

func (*zlibPixelsEncoding) String() string           { return "Zlib" }
func (*zlibPixelsEncoding) Type() encodings.Encoding { return encodingZlib }
func (*zlibPixelsEncoding) Marshal() ([]byte, error) { return nil, nil }

func (e *zlibPixelsEncoding) Read(_ *vnc.ClientConn, rect *vnc.Rectangle) (vnc.Encoding, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(e.r, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("read rfb zlib length: %w", err)
	}
	compLen := binary.BigEndian.Uint32(lenBuf[:])
	if compLen > maxRFBZlibCompressed {
		return nil, fmt.Errorf("rfb zlib payload %d exceeds limit", compLen)
	}
	if cap(e.compBuf) < int(compLen) {
		e.compBuf = make([]byte, compLen)
	} else {
		e.compBuf = e.compBuf[:compLen]
	}
	if compLen > 0 {
		if _, err := io.ReadFull(e.r, e.compBuf); err != nil {
			return nil, fmt.Errorf("read rfb zlib payload: %w", err)
		}
	}

	area := int(rect.Width) * int(rect.Height)
	if area < 0 || area > maxRFBRectPixels {
		return nil, fmt.Errorf("rfb zlib rectangle area %d exceeds limit", area)
	}
	if area == 0 {
		return &rawPixelsEncoding{}, nil
	}

	e.chunk.reset(e.compBuf)
	if e.zr == nil {
		zr, err := zlib.NewReader(&e.chunk)
		if err != nil {
			return nil, fmt.Errorf("init rfb zlib reader: %w", err)
		}
		e.zr = zr
	}

	pix := make([]byte, area*4)
	if _, err := io.ReadFull(e.zr, pix); err != nil {
		return nil, fmt.Errorf("inflate rfb zlib rectangle: %w", err)
	}
	return &rawPixelsEncoding{pix: pix}, nil
}
