package h264

import (
	"fmt"
	"time"
)

const (
	defaultCodec = "avc1.42e01f"
	maxAUSize    = 4 << 20 // 4 MiB safety cap per access unit
)

// AccessUnit represents a complete H.264 Annex-B frame ready for WebCodecs decoding.
type AccessUnit struct {
	Data      []byte
	IsKey     bool
	Codec     string
	Timestamp time.Time
}

// Framer splits an incoming Annex-B H.264 byte stream into complete Access Units,
// caching SPS/PPS parameter sets and ensuring every emitted keyframe is self-contained.
type Framer struct {
	onAU func(AccessUnit) error

	buf     []byte
	scanPos int
	started bool

	sps   []byte
	pps   []byte
	codec string

	auBuf    []byte
	hasVCL   bool
	auIsKey  bool
	auHasSPS bool
	auHasPPS bool
	sentKey  bool
}

func NewFramer(onAU func(AccessUnit) error) *Framer {
	return &Framer{
		onAU:  onAU,
		codec: defaultCodec,
	}
}

// Write implements io.Writer, feeding raw Annex-B bytes into the AU framer.
func (f *Framer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	f.buf = append(f.buf, p...)
	if len(f.buf) > maxAUSize*2 {
		return 0, fmt.Errorf("h264 stream buffer exceeded %d bytes without start code", maxAUSize*2)
	}

	if !f.started {
		idx, scLen := findStartCode(f.buf, 0)
		if idx < 0 {
			if len(f.buf) > 3 {
				copy(f.buf, f.buf[len(f.buf)-3:])
				f.buf = f.buf[:3]
			}
			return len(p), nil
		}
		f.buf = f.buf[idx+scLen:]
		f.scanPos = 0
		f.started = true
	}

	for {
		idx, scLen := findStartCode(f.buf, f.scanPos)
		if idx < 0 {
			if len(f.buf) > 3 {
				f.scanPos = len(f.buf) - 3
			} else {
				f.scanPos = 0
			}
			break
		}
		nal := f.buf[:idx]
		if len(nal) > 0 {
			if err := f.pushNAL(nal); err != nil {
				return 0, err
			}
		}
		rest := f.buf[idx+scLen:]
		copy(f.buf, rest)
		f.buf = f.buf[:len(rest)]
		f.scanPos = 0
	}

	return len(p), nil
}

// Flush emits any trailing buffered NAL/Access Unit at end of stream.
func (f *Framer) Flush() error {
	if f.started && len(f.buf) > 0 {
		if err := f.pushNAL(f.buf); err != nil {
			return err
		}
		f.buf = f.buf[:0]
		f.scanPos = 0
	}
	if f.hasVCL {
		return f.flushCurrentAU()
	}
	f.resetAU()
	return nil
}

func (f *Framer) pushNAL(nal []byte) error {
	if len(nal) == 0 {
		return nil
	}
	nalType := nal[0] & 0x1f
	isVCL := nalType == 1 || nalType == 5
	// first_mb_in_slice == 0 in Exp-Golomb starts with MSB 1 (0x80).
	isFirstSlice := isVCL && len(nal) >= 2 && (nal[1]&0x80) != 0

	if f.hasVCL {
		isHeader := nalType == 9 || nalType == 7 || nalType == 8 || nalType == 6
		if isHeader || isFirstSlice {
			if err := f.flushCurrentAU(); err != nil {
				return err
			}
		}
	}

	switch nalType {
	case 7: // SPS
		f.sps = makeAnnexBNAL(nal)
		if len(nal) >= 4 {
			f.codec = fmt.Sprintf("avc1.%02x%02x%02x", nal[1], nal[2], nal[3])
		}
		f.auHasSPS = true
	case 8: // PPS
		f.pps = makeAnnexBNAL(nal)
		f.auHasPPS = true
	case 5: // IDR slice
		f.auIsKey = true
		f.hasVCL = true
	case 1: // non-IDR slice
		f.hasVCL = true
	}

	if len(f.auBuf)+4+len(nal) > maxAUSize {
		f.resetAU()
		return fmt.Errorf("h264 access unit exceeds %d bytes", maxAUSize)
	}
	f.auBuf = append(f.auBuf, 0x00, 0x00, 0x00, 0x01)
	f.auBuf = append(f.auBuf, nal...)
	return nil
}

func (f *Framer) flushCurrentAU() error {
	defer f.resetAU()
	if !f.hasVCL || len(f.auBuf) == 0 {
		return nil
	}
	if !f.sentKey && !f.auIsKey {
		// Drop delta frames until the first IDR keyframe is observed.
		return nil
	}

	var payload []byte
	if f.auIsKey {
		needSPS := !f.auHasSPS && len(f.sps) > 0
		needPPS := !f.auHasPPS && len(f.pps) > 0
		extra := 0
		if needSPS {
			extra += len(f.sps)
		}
		if needPPS {
			extra += len(f.pps)
		}
		payload = make([]byte, 0, extra+len(f.auBuf))
		if needSPS {
			payload = append(payload, f.sps...)
		}
		if needPPS {
			payload = append(payload, f.pps...)
		}
		payload = append(payload, f.auBuf...)
		f.sentKey = true
	} else {
		payload = make([]byte, len(f.auBuf))
		copy(payload, f.auBuf)
	}

	if f.onAU == nil {
		return nil
	}
	codec := f.codec
	if codec == "" {
		codec = defaultCodec
	}
	return f.onAU(AccessUnit{
		Data:      payload,
		IsKey:     f.auIsKey,
		Codec:     codec,
		Timestamp: time.Now(),
	})
}

func (f *Framer) resetAU() {
	f.auBuf = f.auBuf[:0]
	f.hasVCL = false
	f.auIsKey = false
	f.auHasSPS = false
	f.auHasPPS = false
}

func makeAnnexBNAL(nal []byte) []byte {
	out := make([]byte, 4+len(nal))
	out[0], out[1], out[2], out[3] = 0x00, 0x00, 0x00, 0x01
	copy(out[4:], nal)
	return out
}

func findStartCode(b []byte, from int) (int, int) {
	if from < 0 {
		from = 0
	}
	limit := len(b) - 3
	for i := from; i <= limit; i++ {
		if b[i] == 0x00 && b[i+1] == 0x00 {
			if i+3 < len(b) && b[i+2] == 0x00 && b[i+3] == 0x01 {
				return i, 4
			}
			if b[i+2] == 0x01 {
				return i, 3
			}
		}
	}
	return -1, 0
}
