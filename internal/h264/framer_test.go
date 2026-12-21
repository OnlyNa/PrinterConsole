package h264

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"printer-console/internal/device"
)

func TestFramerParsesChunkedAnnexBAndPrependsSPSPPS(t *testing.T) {
	var aus []AccessUnit
	f := NewFramer(func(au AccessUnit) error {
		aus = append(aus, au)
		return nil
	})

	// Leading delta frame before any keyframe must be dropped.
	deltaBeforeKey := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x11, 0x22}
	// Keyframe with SPS (avc1.42e01f), PPS, IDR.
	sps := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01}
	pps := []byte{0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80}
	idr1 := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21}
	// Subsequent delta frame.
	delta1 := []byte{0x00, 0x00, 0x01, 0x41, 0x9a, 0x33, 0x44}
	// Second keyframe without explicit SPS/PPS -> Framer must prepend cached SPS+PPS.
	idr2 := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x99, 0xaa}

	var stream bytes.Buffer
	stream.Write(deltaBeforeKey)
	stream.Write(sps)
	stream.Write(pps)
	stream.Write(idr1)
	stream.Write(delta1)
	stream.Write(idr2)

	// Feed 3 bytes at a time to exercise split start codes across Writes.
	raw := stream.Bytes()
	for i := 0; i < len(raw); i += 3 {
		end := i + 3
		if end > len(raw) {
			end = len(raw)
		}
		if _, err := f.Write(raw[i:end]); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
	}
	if err := f.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	if len(aus) != 3 {
		t.Fatalf("expected 3 access units (leading delta dropped), got %d", len(aus))
	}

	if !aus[0].IsKey || aus[0].Codec != "avc1.42e01f" {
		t.Fatalf("unexpected first AU: isKey=%v codec=%s", aus[0].IsKey, aus[0].Codec)
	}
	if !bytes.Contains(aus[0].Data, []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f}) {
		t.Fatalf("expected first keyframe to include SPS")
	}

	if aus[1].IsKey {
		t.Fatalf("expected second AU to be delta frame")
	}
	if !bytes.Equal(aus[1].Data, []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x33, 0x44}) {
		t.Fatalf("unexpected delta AU bytes: %x", aus[1].Data)
	}

	if !aus[2].IsKey {
		t.Fatalf("expected third AU to be keyframe")
	}
	if !bytes.Contains(aus[2].Data, []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f}) ||
		!bytes.Contains(aus[2].Data, []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80}) {
		t.Fatalf("expected second keyframe without inline SPS/PPS to have cached SPS+PPS prepended, got %x", aus[2].Data)
	}
}

func TestBuildCaptureCommandValidationAndFlags(t *testing.T) {
	dev := &device.Device{
		ID:             "dev-1",
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
	}
	cmd, err := BuildCaptureCommand(dev, CaptureOptions{FPS: 30, Bitrate: 2200000})
	if err != nil {
		t.Fatalf("BuildCaptureCommand failed: %v", err)
	}
	for _, want := range []string{"mpph264enc", "bps=2200000", "gop=30", "format=NV12", "ximagesrc", "H264_ERR:"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected command to contain %q, got %s", want, cmd)
		}
	}

	bad := &device.Device{
		ID:             "dev-bad",
		X11Display:     ":0; rm -rf /",
		XauthorityPath: "/home/anisoprint/.Xauthority",
	}
	if _, err := BuildCaptureCommand(bad, CaptureOptions{}); err == nil {
		t.Fatal("expected invalid X11Display to fail validation")
	}

	if !IsUnavailableError(errors.New("exit 12: H264_ERR:missing gst plugin mpph264enc")) {
		t.Fatal("expected IsUnavailableError to match H264_ERR marker")
	}
}
