package h264

import (
	"fmt"
	"strings"

	"printer-console/internal/device"
	"printer-console/internal/security"
)

const unavailableMarker = "H264_ERR:"

// CaptureOptions configures the remote hardware H.264 capture pipeline.
type CaptureOptions struct {
	FPS     int
	Bitrate int
	GOP     int
}

func (o CaptureOptions) Normalize() CaptureOptions {
	fps := o.FPS
	if fps <= 0 {
		fps = 30
	} else if fps < 5 {
		fps = 5
	} else if fps > 60 {
		fps = 60
	}

	bps := o.Bitrate
	if bps <= 0 {
		bps = 2_200_000
	} else if bps < 300_000 {
		bps = 300_000
	} else if bps > 8_000_000 {
		bps = 8_000_000
	}

	gop := o.GOP
	if gop <= 0 {
		gop = fps
	} else if gop < 5 {
		gop = 5
	} else if gop > 120 {
		gop = 120
	}

	return CaptureOptions{
		FPS:     fps,
		Bitrate: bps,
		GOP:     gop,
	}
}

// BuildCaptureCommand constructs a POSIX shell command that validates GStreamer
// RKMPP hardware encoding availability and streams H.264 Annex-B AUs to stdout.
func BuildCaptureCommand(dev *device.Device, opts CaptureOptions) (string, error) {
	if dev == nil {
		return "", fmt.Errorf("device is nil")
	}
	if err := security.ValidateX11Display(dev.X11Display); err != nil {
		return "", err
	}
	if err := security.ValidateXauthorityPath(dev.XauthorityPath); err != nil {
		return "", err
	}

	norm := opts.Normalize()
	script := fmt.Sprintf(`
set -e
export DISPLAY=%s
export XAUTHORITY=%s
if ! command -v gst-launch-1.0 >/dev/null 2>&1; then
  echo "H264_ERR:gst-launch-1.0 missing" >&2
  exit 12
fi
for plugin in ximagesrc mpph264enc h264parse videoconvert; do
  if ! gst-inspect-1.0 "$plugin" >/dev/null 2>&1; then
    echo "H264_ERR:missing gst plugin $plugin" >&2
    exit 12
  fi
done
VC_PROPS="dither=none"
if gst-inspect-1.0 videoconvert 2>/dev/null | grep -q "n-threads"; then
  VC_PROPS="n-threads=4 dither=none"
fi
exec gst-launch-1.0 -q \
  ximagesrc display-name=%s use-damage=false show-pointer=true \
  ! video/x-raw,framerate=%d/1 \
  ! queue leaky=downstream max-size-buffers=2 max-size-bytes=0 max-size-time=0 \
  ! videoconvert $VC_PROPS ! video/x-raw,format=NV12 \
  ! mpph264enc bps=%d gop=%d profile=baseline header-mode=each-idr \
  ! h264parse config-interval=-1 \
  ! video/x-h264,stream-format=byte-stream,alignment=au \
  ! fdsink fd=1
`,
		security.ShellQuote(dev.X11Display),
		security.ShellQuote(dev.XauthorityPath),
		security.ShellQuote(dev.X11Display),
		norm.FPS,
		norm.Bitrate,
		norm.GOP,
	)

	return "sh -c " + security.ShellQuote(script), nil
}

// IsUnavailableError reports whether the remote host explicitly signaled that
// hardware H.264 capture is not available so the caller can fall back to VNC.
func IsUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), unavailableMarker)
}
