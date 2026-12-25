package rfb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	vnc "github.com/kward/go-vnc"
	"github.com/kward/go-vnc/buttons"
	"github.com/kward/go-vnc/keys"
)

var (
	ErrNotConnected   = errors.New("server rfb client is not connected")
	ErrStaleFrame     = errors.New("frame_id is stale or expired; fetch a new screenshot before interacting")
	ErrOutOfBounds    = errors.New("coordinates are outside framebuffer bounds")
	ErrUnsupportedKey = errors.New("unsupported key or character for X11 RFB KeyEvent")
)

// standardPixelFormat uses 32-bit little-endian true-color RGBA (8 bits per channel)
// so Color.Unmarshal yields exact 0..255 R/G/B values.
var standardPixelFormat = vnc.PixelFormat{
	BPP:        32,
	Depth:      24,
	BigEndian:  false,
	TrueColor:  true,
	RedMax:     255,
	GreenMax:   255,
	BlueMax:    255,
	RedShift:   0,
	GreenShift: 8,
	BlueShift:  16,
}

func init() {
	// Keep swipe/pointer transitions responsive while preserving short UI settle.
	vnc.SetSettle(5 * time.Millisecond)
}

// ScreenInfo summarizes the live RFB framebuffer geometry and latest frame metadata.
type ScreenInfo struct {
	DeviceID    string    `json:"device_id"`
	Connected   bool      `json:"connected"`
	DesktopName string    `json:"desktop_name,omitempty"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	LastFrameID string    `json:"last_frame_id,omitempty"`
	LastFrameAt time.Time `json:"last_frame_at,omitempty"`
}

// Screenshot holds a freshly captured framebuffer image and its metadata.
type Screenshot struct {
	DeviceID  string    `json:"device_id"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	FrameID   string    `json:"frame_id"`
	Timestamp time.Time `json:"timestamp"`
	Format    string    `json:"format"`
	Data      []byte    `json:"-"`
}

// DialFunc opens a net.Conn to the target device's VNC endpoint (typically via SSH Direct TCP/IP).
type DialFunc func(ctx context.Context, deviceID string) (net.Conn, string, error)

// DeviceClient wraps one server-side go-vnc client for a single device, maintaining
// the in-memory RGBA framebuffer, frame versioning, and serialized input delivery.
type DeviceClient struct {
	deviceID string
	mu       sync.Mutex // serializes RFB operations and protects framebuffer state

	conn             *vnc.ClientConn
	cfg              *vnc.ClientConfig
	fb               *image.RGBA
	fbSeq            uint64
	hashedSeq        uint64
	hashSeed         maphash.Seed
	fbHash           uint64
	frameSeq         uint64
	lastFrameID      string
	lastFrameAt      time.Time
	hasFullSync      bool
	cachedPNGFrameID string
	cachedPNG        []byte
	cachedJPGFrameID string
	cachedJPG        []byte
	lastUsedUnixNano atomic.Int64
	closedErr        error
	doneCh           chan struct{}
	updateSig        chan struct{}
}

func (dc *DeviceClient) touch() {
	dc.lastUsedUnixNano.Store(time.Now().UnixNano())
}

func (dc *DeviceClient) idleDuration(now time.Time) time.Duration {
	ts := dc.lastUsedUnixNano.Load()
	if ts == 0 {
		return 0
	}
	return now.Sub(time.Unix(0, ts))
}

// Manager pools on-demand server-side RFB clients for MCP / backend inspection
// and automatically closes idle connections.
// 服务端 RFB Client 管理器：按需建立独立 SSH Channel 连接到 x11vnc，
// 维护内存帧缓冲与帧标识，空闲超时自动回收连接，不依赖浏览器 Canvas。
type Manager struct {
	mu          sync.Mutex
	clients     map[string]*DeviceClient
	dialLocks   map[string]*sync.Mutex
	dialer      DialFunc
	idleTimeout time.Duration
	maxFrameAge time.Duration
	stopCh      chan struct{}
	stopOnce    sync.Once
}

func NewManager(dialer DialFunc, idleTimeout time.Duration) *Manager {
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}
	m := &Manager{
		clients:     make(map[string]*DeviceClient),
		dialLocks:   make(map[string]*sync.Mutex),
		dialer:      dialer,
		idleTimeout: idleTimeout,
		maxFrameAge: 30 * time.Second,
		stopCh:      make(chan struct{}),
	}
	go m.reapIdleLoop()
	return m
}

func (m *Manager) dialLock(deviceID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.dialLocks[deviceID]
	if !ok {
		lk = &sync.Mutex{}
		m.dialLocks[deviceID] = lk
	}
	return lk
}

func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.mu.Lock()
	list := make([]*DeviceClient, 0, len(m.clients))
	for id, c := range m.clients {
		list = append(list, c)
		delete(m.clients, id)
	}
	m.mu.Unlock()
	for _, c := range list {
		c.close()
	}
}

func (m *Manager) reapIdleLoop() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			m.mu.Lock()
			var stale []*DeviceClient
			for id, c := range m.clients {
				if c.idleDuration(now) > m.idleTimeout {
					stale = append(stale, c)
					delete(m.clients, id)
				}
			}
			m.mu.Unlock()
			for _, c := range stale {
				c.close()
			}
		}
	}
}

func (m *Manager) Disconnect(deviceID string) {
	m.mu.Lock()
	c := m.clients[deviceID]
	delete(m.clients, deviceID)
	m.mu.Unlock()
	if c != nil {
		c.close()
	}
}

func (m *Manager) IsConnected(deviceID string) bool {
	m.mu.Lock()
	c := m.clients[deviceID]
	m.mu.Unlock()
	if c == nil {
		return false
	}
	select {
	case <-c.doneCh:
		return false
	default:
		return true
	}
}

func (m *Manager) EnsureConnected(ctx context.Context, deviceID string) (*DeviceClient, error) {
	m.mu.Lock()
	existing := m.clients[deviceID]
	m.mu.Unlock()

	if existing != nil {
		select {
		case <-existing.doneCh:
			m.Disconnect(deviceID)
		default:
			existing.touch()
			return existing, nil
		}
	}

	lk := m.dialLock(deviceID)
	lk.Lock()
	defer lk.Unlock()

	m.mu.Lock()
	existing = m.clients[deviceID]
	m.mu.Unlock()
	if existing != nil {
		select {
		case <-existing.doneCh:
			m.Disconnect(deviceID)
		default:
			existing.touch()
			return existing, nil
		}
	}

	netConn, vncPass, err := m.dialer(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	compatConn := newRFB38CompatConn(netConn)
	cfg := vnc.NewClientConfig(vncPass)
	cfg.ServerMessageCh = make(chan vnc.ServerMessage, 16)
	conn, err := vnc.Connect(ctx, compatConn, cfg)
	if err != nil {
		_ = netConn.Close()
		return nil, fmt.Errorf("rfb handshake failed: %w", err)
	}
	if err := conn.SetPixelFormat(standardPixelFormat); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("rfb SetPixelFormat failed: %w", err)
	}
	if err := conn.SetEncodings(vnc.Encodings{
		newZlibPixelsEncoding(compatConn),
		newCopyRectEncoding(compatConn),
		newRawPixelsEncoding(compatConn),
		&vnc.DesktopSizePseudoEncoding{},
	}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("rfb SetEncodings failed: %w", err)
	}

	w := int(conn.FramebufferWidth())
	h := int(conn.FramebufferHeight())
	dc := &DeviceClient{
		deviceID:  deviceID,
		conn:      conn,
		cfg:       cfg,
		fb:        image.NewRGBA(image.Rect(0, 0, w, h)),
		hashSeed:  maphash.MakeSeed(),
		doneCh:    make(chan struct{}),
		updateSig: make(chan struct{}, 8),
	}
	dc.touch()
	go dc.readLoop()

	m.mu.Lock()
	if prev := m.clients[deviceID]; prev != nil {
		prev.close()
	}
	m.clients[deviceID] = dc
	m.mu.Unlock()
	return dc, nil
}

func (dc *DeviceClient) close() {
	dc.mu.Lock()
	conn := dc.conn
	dc.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (dc *DeviceClient) readLoop() {
	defer close(dc.doneCh)
	listenDone := make(chan struct{})
	go func() {
		defer close(listenDone)
		_ = dc.conn.ListenAndHandle()
		dc.close()
	}()

	for {
		select {
		case <-listenDone:
			return
		case msg, ok := <-dc.cfg.ServerMessageCh:
			if !ok {
				return
			}
			fbu, ok := msg.(*vnc.FramebufferUpdate)
			if !ok {
				continue
			}
			dc.applyUpdate(fbu)
			select {
			case dc.updateSig <- struct{}{}:
			default:
			}
		}
	}
}

func (dc *DeviceClient) applyUpdate(fbu *vnc.FramebufferUpdate) {
	dc.mu.Lock()
	defer dc.mu.Unlock()

	modified := false
	for _, rect := range fbu.Rects {
		switch enc := rect.Enc.(type) {
		case *vnc.DesktopSizePseudoEncoding:
			w, h := int(rect.Width), int(rect.Height)
			if w > 0 && h > 0 {
				dc.fb = image.NewRGBA(image.Rect(0, 0, w, h))
				dc.hasFullSync = false
				modified = true
			}
		case *rawPixelsEncoding:
			fbW := dc.fb.Bounds().Dx()
			fbH := dc.fb.Bounds().Dy()
			rectX, rectY := int(rect.X), int(rect.Y)
			rectW, rectH := int(rect.Width), int(rect.Height)
			if rectX >= fbW || rectY >= fbH || rectW <= 0 || rectH <= 0 {
				continue
			}
			copyW := rectW
			if rectX+copyW > fbW {
				copyW = fbW - rectX
			}
			copyH := rectH
			if rectY+copyH > fbH {
				copyH = fbH - rectY
			}
			srcStride := rectW * 4
			dstStride := dc.fb.Stride
			rowBytes := copyW * 4
			for ry := 0; ry < copyH; ry++ {
				srcOff := ry * srcStride
				if srcOff+rowBytes > len(enc.pix) {
					break
				}
				dstOff := (rectY+ry)*dstStride + rectX*4
				dstRow := dc.fb.Pix[dstOff : dstOff+rowBytes]
				copy(dstRow, enc.pix[srcOff:srcOff+rowBytes])
				for i := 3; i < rowBytes; i += 4 {
					dstRow[i] = 255
				}
			}
			modified = true
		case *copyRectEncoding:
			fbW := dc.fb.Bounds().Dx()
			fbH := dc.fb.Bounds().Dy()
			dstX, dstY := int(rect.X), int(rect.Y)
			srcX, srcY := int(enc.srcX), int(enc.srcY)
			copyW, copyH := int(rect.Width), int(rect.Height)
			if dstX >= fbW || dstY >= fbH || srcX >= fbW || srcY >= fbH || copyW <= 0 || copyH <= 0 {
				continue
			}
			if dstX+copyW > fbW {
				copyW = fbW - dstX
			}
			if srcX+copyW > fbW {
				copyW = fbW - srcX
			}
			if dstY+copyH > fbH {
				copyH = fbH - dstY
			}
			if srcY+copyH > fbH {
				copyH = fbH - srcY
			}
			rowBytes := copyW * 4
			stride := dc.fb.Stride
			if dstY > srcY {
				for ry := copyH - 1; ry >= 0; ry-- {
					sOff := (srcY+ry)*stride + srcX*4
					dOff := (dstY+ry)*stride + dstX*4
					copy(dc.fb.Pix[dOff:dOff+rowBytes], dc.fb.Pix[sOff:sOff+rowBytes])
				}
			} else {
				for ry := 0; ry < copyH; ry++ {
					sOff := (srcY+ry)*stride + srcX*4
					dOff := (dstY+ry)*stride + dstX*4
					copy(dc.fb.Pix[dOff:dOff+rowBytes], dc.fb.Pix[sOff:sOff+rowBytes])
				}
			}
			modified = true
		case *vnc.RawEncoding:
			fbW := dc.fb.Bounds().Dx()
			fbH := dc.fb.Bounds().Dy()
			rectX, rectY := int(rect.X), int(rect.Y)
			rectW, rectH := int(rect.Width), int(rect.Height)
			copyW := rectW
			if rectX+copyW > fbW {
				copyW = fbW - rectX
			}
			copyH := rectH
			if rectY+copyH > fbH {
				copyH = fbH - rectY
			}
			for ry := 0; ry < copyH; ry++ {
				srcRow := ry * rectW
				dstOff := (rectY+ry)*dc.fb.Stride + rectX*4
				for rx := 0; rx < copyW; rx++ {
					idx := srcRow + rx
					if idx >= len(enc.Colors) {
						break
					}
					c := enc.Colors[idx]
					off := dstOff + rx*4
					dc.fb.Pix[off+0] = uint8(c.R)
					dc.fb.Pix[off+1] = uint8(c.G)
					dc.fb.Pix[off+2] = uint8(c.B)
					dc.fb.Pix[off+3] = 255
				}
			}
			modified = true
		}
	}
	if modified {
		dc.fbSeq++
	}
}

func (dc *DeviceClient) requestAndWaitFrame(ctx context.Context, incremental bool, waitTimeout time.Duration) (bool, error) {
	select {
	case <-dc.doneCh:
		return false, ErrNotConnected
	default:
	}

	// Drain stale notifications before requesting fresh frame.
	for {
		select {
		case <-dc.updateSig:
		default:
			goto drained
		}
	}
drained:
	dc.mu.Lock()
	w := uint16(dc.fb.Bounds().Dx())
	h := uint16(dc.fb.Bounds().Dy())
	dc.mu.Unlock()
	dc.touch()

	if w == 0 || h == 0 {
		w = dc.conn.FramebufferWidth()
		h = dc.conn.FramebufferHeight()
	}

	if err := dc.conn.FramebufferUpdateRequest(incremental, 0, 0, w, h); err != nil {
		return false, err
	}

	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-dc.doneCh:
		return false, ErrNotConnected
	case <-dc.updateSig:
		return true, nil
	case <-timer.C:
		return false, nil
	}
}

func (m *Manager) GetScreenInfo(ctx context.Context, deviceID string) (ScreenInfo, error) {
	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return ScreenInfo{}, err
	}
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.touch()
	return ScreenInfo{
		DeviceID:    deviceID,
		Connected:   true,
		DesktopName: dc.conn.DesktopName(),
		Width:       dc.fb.Bounds().Dx(),
		Height:      dc.fb.Bounds().Dy(),
		LastFrameID: dc.lastFrameID,
		LastFrameAt: dc.lastFrameAt,
	}, nil
}

// syncFramebuffer fetches a full or incremental RFB update and refreshes the
// device's frame_id without performing image compression.
func (dc *DeviceClient) syncFramebuffer(ctx context.Context) (frameID string, ts time.Time, err error) {
	dc.mu.Lock()
	needFull := !dc.hasFullSync
	dc.mu.Unlock()

	if needFull {
		updated, reqErr := dc.requestAndWaitFrame(ctx, false, 5*time.Second)
		if reqErr != nil {
			return "", time.Time{}, reqErr
		}
		if !updated {
			return "", time.Time{}, fmt.Errorf("timed out waiting for initial framebuffer from device")
		}
		dc.mu.Lock()
		dc.hasFullSync = true
		dc.mu.Unlock()
	} else {
		// Request incremental delta; if no pixel changed within 250ms, framebuffer is current.
		if _, reqErr := dc.requestAndWaitFrame(ctx, true, 250*time.Millisecond); reqErr != nil {
			return "", time.Time{}, reqErr
		}
	}

	dc.mu.Lock()
	defer dc.mu.Unlock()

	now := time.Now().UTC()
	if dc.lastFrameID == "" || dc.fbSeq != dc.hashedSeq {
		h := maphash.Bytes(dc.hashSeed, dc.fb.Pix)
		dc.hashedSeq = dc.fbSeq
		if h != dc.fbHash || dc.lastFrameID == "" {
			dc.frameSeq++
			dc.fbHash = h
			dc.lastFrameID = fmt.Sprintf("frame-%d", dc.frameSeq)
			dc.cachedPNGFrameID = ""
			dc.cachedPNG = nil
			dc.cachedJPGFrameID = ""
			dc.cachedJPG = nil
		}
	}
	dc.lastFrameAt = now
	dc.touch()
	return dc.lastFrameID, now, nil
}

// encodeCurrentFrame encodes the current framebuffer to PNG or JPEG, reusing a
// cached image for identical frame_ids and performing compression outside dc.mu.
func (dc *DeviceClient) encodeCurrentFrame(format string, ts time.Time) (*Screenshot, error) {
	if format == "jpg" {
		format = "jpeg"
	}

	dc.mu.Lock()
	frameID := dc.lastFrameID
	w := dc.fb.Bounds().Dx()
	h := dc.fb.Bounds().Dy()
	if format == "png" && dc.cachedPNGFrameID == frameID && len(dc.cachedPNG) > 0 {
		out := append([]byte(nil), dc.cachedPNG...)
		dc.mu.Unlock()
		return &Screenshot{
			DeviceID:  dc.deviceID,
			Width:     w,
			Height:    h,
			FrameID:   frameID,
			Timestamp: ts,
			Format:    format,
			Data:      out,
		}, nil
	}
	if format == "jpeg" && dc.cachedJPGFrameID == frameID && len(dc.cachedJPG) > 0 {
		out := append([]byte(nil), dc.cachedJPG...)
		dc.mu.Unlock()
		return &Screenshot{
			DeviceID:  dc.deviceID,
			Width:     w,
			Height:    h,
			FrameID:   frameID,
			Timestamp: ts,
			Format:    format,
			Data:      out,
		}, nil
	}

	// Copy framebuffer bytes under lock, then run CPU-heavy image encoding unlocked
	// so incoming RFB updates and input events are not stalled.
	pixCopy := make([]byte, len(dc.fb.Pix))
	copy(pixCopy, dc.fb.Pix)
	snap := &image.RGBA{
		Pix:    pixCopy,
		Stride: dc.fb.Stride,
		Rect:   dc.fb.Rect,
	}
	dc.mu.Unlock()

	var buf bytes.Buffer
	if format == "png" {
		if err := png.Encode(&buf, snap); err != nil {
			return nil, fmt.Errorf("encode png: %w", err)
		}
	} else {
		if err := jpeg.Encode(&buf, snap, &jpeg.Options{Quality: 85}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
	}
	encoded := buf.Bytes()

	dc.mu.Lock()
	if dc.lastFrameID == frameID {
		if format == "png" {
			dc.cachedPNGFrameID = frameID
			dc.cachedPNG = append([]byte(nil), encoded...)
		} else {
			dc.cachedJPGFrameID = frameID
			dc.cachedJPG = append([]byte(nil), encoded...)
		}
	}
	dc.mu.Unlock()

	return &Screenshot{
		DeviceID:  dc.deviceID,
		Width:     w,
		Height:    h,
		FrameID:   frameID,
		Timestamp: ts,
		Format:    format,
		Data:      encoded,
	}, nil
}

// CaptureScreenshot triggers a live FramebufferUpdateRequest and encodes the
// resulting framebuffer into PNG or JPEG, returning fresh metadata and frame_id.
func (m *Manager) CaptureScreenshot(ctx context.Context, deviceID string, format string) (*Screenshot, error) {
	if format == "" {
		format = "png"
	}
	format = strings.ToLower(format)
	if format != "png" && format != "jpeg" && format != "jpg" {
		return nil, fmt.Errorf("unsupported screenshot format %q (expected png or jpeg)", format)
	}

	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	_, ts, err := dc.syncFramebuffer(ctx)
	if err != nil {
		return nil, err
	}
	return dc.encodeCurrentFrame(format, ts)
}

// WaitForScreenChange polls incremental updates until framebuffer content changes
// relative to sinceFrameID or timeout elapses, encoding PNG only once on return.
func (m *Manager) WaitForScreenChange(ctx context.Context, deviceID, sinceFrameID string, timeout time.Duration) (*Screenshot, bool, error) {
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 5 * time.Second
	}
	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(timeout)
	for {
		frameID, ts, err := dc.syncFramebuffer(ctx)
		if err != nil {
			return nil, false, err
		}
		if sinceFrameID == "" || frameID != sinceFrameID {
			shot, encErr := dc.encodeCurrentFrame("png", ts)
			if encErr != nil {
				return nil, false, encErr
			}
			return shot, true, nil
		}
		if time.Now().After(deadline) {
			shot, encErr := dc.encodeCurrentFrame("png", ts)
			if encErr != nil {
				return nil, false, encErr
			}
			return shot, false, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (dc *DeviceClient) validateFrameAndBounds(frameID string, coords ...[2]int) error {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if !dc.hasFullSync || dc.lastFrameID == "" {
		return fmt.Errorf("%w: no screenshot captured yet", ErrStaleFrame)
	}
	if frameID != "" && frameID != dc.lastFrameID {
		return fmt.Errorf("%w: expected current %s, got %s", ErrStaleFrame, dc.lastFrameID, frameID)
	}
	if time.Since(dc.lastFrameAt) > 30*time.Second {
		return fmt.Errorf("%w: screenshot older than 30s", ErrStaleFrame)
	}
	w := dc.fb.Bounds().Dx()
	h := dc.fb.Bounds().Dy()
	for _, pt := range coords {
		if pt[0] < 0 || pt[0] >= w || pt[1] < 0 || pt[1] >= h {
			return fmt.Errorf("%w: (%d, %d) outside %dx%d", ErrOutOfBounds, pt[0], pt[1], w, h)
		}
	}
	dc.touch()
	return nil
}

func (m *Manager) Click(ctx context.Context, deviceID, frameID string, x, y int, buttonName string) error {
	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return err
	}
	if err := dc.validateFrameAndBounds(frameID, [2]int{x, y}); err != nil {
		return err
	}
	btn, err := parseButton(buttonName)
	if err != nil {
		return err
	}

	dc.mu.Lock()
	defer dc.mu.Unlock()
	// Always release pointer button on exit even if subsequent step fails.
	released := false
	defer func() {
		if !released {
			_ = dc.conn.PointerEvent(0, uint16(x), uint16(y))
		}
	}()
	if err := dc.conn.PointerEvent(0, uint16(x), uint16(y)); err != nil {
		return err
	}
	if err := dc.conn.PointerEvent(btn, uint16(x), uint16(y)); err != nil {
		return err
	}
	time.Sleep(35 * time.Millisecond)
	if err := dc.conn.PointerEvent(0, uint16(x), uint16(y)); err != nil {
		return err
	}
	released = true
	return nil
}

func (m *Manager) DragOrSwipe(ctx context.Context, deviceID, frameID string, x1, y1, x2, y2, durationMs int) error {
	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return err
	}
	if err := dc.validateFrameAndBounds(frameID, [2]int{x1, y1}, [2]int{x2, y2}); err != nil {
		return err
	}
	if durationMs <= 0 {
		durationMs = 250
	}
	if durationMs > 5000 {
		durationMs = 5000
	}
	steps := durationMs / 25
	if steps < 4 {
		steps = 4
	}
	if steps > 40 {
		steps = 40
	}
	stepDelay := time.Duration(durationMs/steps) * time.Millisecond

	dc.mu.Lock()
	defer dc.mu.Unlock()
	curX, curY := uint16(x1), uint16(y1)
	defer func() {
		_ = dc.conn.PointerEvent(0, curX, curY)
	}()

	if err := dc.conn.PointerEvent(0, curX, curY); err != nil {
		return err
	}
	if err := dc.conn.PointerEvent(buttons.Left, curX, curY); err != nil {
		return err
	}
	for i := 1; i <= steps; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		curX = uint16(x1 + ((x2-x1)*i)/steps)
		curY = uint16(y1 + ((y2-y1)*i)/steps)
		if err := dc.conn.PointerEvent(buttons.Left, curX, curY); err != nil {
			return err
		}
		time.Sleep(stepDelay)
	}
	return dc.conn.PointerEvent(0, curX, curY)
}

func (m *Manager) PressKey(ctx context.Context, deviceID, keyName string) error {
	ks, err := ResolveKeySym(keyName)
	if err != nil {
		return err
	}
	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return err
	}
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.touch()
	defer func() {
		_ = dc.conn.KeyEvent(ks, false)
	}()
	if err := dc.conn.KeyEvent(ks, true); err != nil {
		return err
	}
	time.Sleep(25 * time.Millisecond)
	return dc.conn.KeyEvent(ks, false)
}

func (m *Manager) TypeText(ctx context.Context, deviceID, text string) error {
	if text == "" {
		return fmt.Errorf("text must not be empty")
	}
	// Pre-validate every rune so unsupported Unicode characters fail fast without
	// sending partial keystrokes.
	var seq []keys.Key
	for _, r := range text {
		ks, ok := runeToKeySym(r)
		if !ok {
			return fmt.Errorf("%w: character %q (U+%04X) cannot be typed over raw X11 KeySym", ErrUnsupportedKey, r, r)
		}
		seq = append(seq, ks)
	}

	dc, err := m.EnsureConnected(ctx, deviceID)
	if err != nil {
		return err
	}
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.touch()

	for _, ks := range seq {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := dc.conn.KeyEvent(ks, true); err != nil {
			return err
		}
		if err := dc.conn.KeyEvent(ks, false); err != nil {
			_ = dc.conn.KeyEvent(ks, false)
			return err
		}
	}
	return nil
}

func parseButton(name string) (buttons.Button, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "left":
		return buttons.Left, nil
	case "middle":
		return buttons.Middle, nil
	case "right":
		return buttons.Right, nil
	default:
		return 0, fmt.Errorf("unsupported mouse button %q", name)
	}
}

func runeToKeySym(r rune) (keys.Key, bool) {
	if r == '\n' || r == '\r' {
		return keys.Return, true
	}
	if r == '\t' {
		return keys.Tab, true
	}
	if r >= 0x20 && r <= 0x7e {
		return keys.Key(r), true
	}
	return keys.FromRune(r)
}

// ResolveKeySym maps human-friendly key names and single characters to X11 KeySyms.
func ResolveKeySym(name string) (keys.Key, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return 0, fmt.Errorf("%w: empty key", ErrUnsupportedKey)
	}
	switch strings.ToLower(trimmed) {
	case "enter", "return":
		return keys.Return, nil
	case "esc", "escape":
		return keys.Escape, nil
	case "tab":
		return keys.Tab, nil
	case "backspace":
		return keys.BackSpace, nil
	case "space":
		return keys.Space, nil
	case "delete", "del":
		return keys.Delete, nil
	case "home":
		return keys.Home, nil
	case "end":
		return keys.End, nil
	case "pageup", "page_up":
		return keys.PageUp, nil
	case "pagedown", "page_down":
		return keys.PageDown, nil
	case "up", "arrowup":
		return keys.Up, nil
	case "down", "arrowdown":
		return keys.Down, nil
	case "left", "arrowleft":
		return keys.Left, nil
	case "right", "arrowright":
		return keys.Right, nil
	case "f1":
		return keys.F1, nil
	case "f2":
		return keys.F2, nil
	case "f3":
		return keys.F3, nil
	case "f4":
		return keys.F4, nil
	case "f5":
		return keys.F5, nil
	case "f6":
		return keys.F6, nil
	case "f7":
		return keys.F7, nil
	case "f8":
		return keys.F8, nil
	case "f9":
		return keys.F9, nil
	case "f10":
		return keys.F10, nil
	case "f11":
		return keys.F11, nil
	case "f12":
		return keys.F12, nil
	}
	runes := []rune(trimmed)
	if len(runes) == 1 {
		if ks, ok := runeToKeySym(runes[0]); ok {
			return ks, nil
		}
	}
	return 0, fmt.Errorf("%w: %q", ErrUnsupportedKey, name)
}

// Helper used by tests/rendering to ensure RGBA conversion consistency.
func ColorAt(img *image.RGBA, x, y int) color.RGBA {
	return img.RGBAAt(x, y)
}
