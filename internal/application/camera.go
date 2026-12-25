package application

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/discovery"
)

type DeviceCamera struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Location       string `json:"location,omitempty"`
	Service        string `json:"service,omitempty"`
	Enabled        bool   `json:"enabled"`
	TargetFPS      int    `json:"target_fps,omitempty"`
	FlipHorizontal bool   `json:"flip_horizontal"`
	FlipVertical   bool   `json:"flip_vertical"`
	Rotation       int    `json:"rotation"`
	AspectRatio    string `json:"aspect_ratio,omitempty"`
	HasStream      bool   `json:"has_stream"`
	HasSnapshot    bool   `json:"has_snapshot"`
	StreamURL      string `json:"stream_url,omitempty"`
	SnapshotURL    string `json:"snapshot_url,omitempty"`
	SourceURL      string `json:"source_url,omitempty"`
}

type DeviceCamerasState struct {
	DeviceID     string         `json:"device_id"`
	Endpoint     string         `json:"endpoint,omitempty"`
	Reachable    bool           `json:"reachable"`
	AuthRequired bool           `json:"auth_required,omitempty"`
	Error        string         `json:"error,omitempty"`
	Cameras      []DeviceCamera `json:"cameras"`
}

const cameraMetadataCacheTTL = 45 * time.Second

type cachedDeviceWebcams struct {
	activeBase string
	host       string
	port       int
	httpsPort  int
	prefix     string
	cameras    []discovery.MoonrakerWebcam
	expiresAt  time.Time
}

func (s *Service) invalidateCameraCache(deviceID string) {
	if s == nil {
		return
	}
	s.cameraCacheMu.Lock()
	delete(s.cameraCache, deviceID)
	s.cameraCacheMu.Unlock()
}

func (s *Service) resolveDeviceWebcams(ctx context.Context, dev *device.Device, useCache bool) (string, []discovery.MoonrakerWebcam, error) {
	if useCache && s != nil && dev != nil {
		now := time.Now()
		s.cameraCacheMu.RLock()
		entry, ok := s.cameraCache[dev.ID]
		s.cameraCacheMu.RUnlock()
		if ok && now.Before(entry.expiresAt) &&
			entry.host == dev.Host &&
			entry.port == dev.MoonrakerPort &&
			entry.httpsPort == dev.MoonrakerHTTPSPort &&
			entry.prefix == dev.MoonrakerRoutePrefix {
			return entry.activeBase, append([]discovery.MoonrakerWebcam(nil), entry.cameras...), nil
		}
	}

	baseURLs := moonrakerURLsForDevice(dev)
	activeBase, cams, err := discovery.FetchMoonrakerWebcams(ctx, baseURLs)
	if err != nil {
		return activeBase, nil, wrapMoonrakerError(err)
	}
	if len(cams) == 0 {
		if fallback := discovery.ProbeDefaultWebcamSnapshot(ctx, dev.Host); fallback != nil {
			cams = append(cams, *fallback)
		}
	}
	if s != nil && dev != nil {
		s.cameraCacheMu.Lock()
		if s.cameraCache == nil {
			s.cameraCache = make(map[string]cachedDeviceWebcams)
		}
		s.cameraCache[dev.ID] = cachedDeviceWebcams{
			activeBase: activeBase,
			host:       dev.Host,
			port:       dev.MoonrakerPort,
			httpsPort:  dev.MoonrakerHTTPSPort,
			prefix:     dev.MoonrakerRoutePrefix,
			cameras:    append([]discovery.MoonrakerWebcam(nil), cams...),
			expiresAt:  time.Now().Add(cameraMetadataCacheTTL),
		}
		s.cameraCacheMu.Unlock()
	}
	return activeBase, cams, nil
}

func (s *Service) GetDeviceCameras(ctx context.Context, deviceID string) (DeviceCamerasState, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return DeviceCamerasState{}, err
	}
	baseURLs := moonrakerURLsForDevice(dev)
	state := DeviceCamerasState{
		DeviceID: dev.ID,
		Cameras:  []DeviceCamera{},
	}
	if len(baseURLs) > 0 {
		state.Endpoint = baseURLs[0]
	}

	activeBase, cams, err := s.resolveDeviceWebcams(ctx, dev, false)
	if activeBase != "" {
		state.Endpoint = activeBase
	}
	if err != nil {
		state.Error = err.Error()
		if err == ErrMoonrakerAuthRequired || strings.Contains(err.Error(), ErrMoonrakerAuthRequired.Error()) {
			state.AuthRequired = true
			state.Reachable = true
		}
		return state, nil
	}

	state.Reachable = true
	for _, cam := range cams {
		streamCandidates := discovery.ResolveDeviceCameraURLs(dev, activeBase, cam.StreamURL)
		snapCandidates := discovery.ResolveDeviceCameraURLs(dev, activeBase, cam.SnapshotURL)
		dc := DeviceCamera{
			ID:             cam.UID,
			Name:           cam.Name,
			Location:       cam.Location,
			Service:        cam.Service,
			Enabled:        cam.Enabled,
			TargetFPS:      cam.TargetFPS,
			FlipHorizontal: cam.FlipHorizontal,
			FlipVertical:   cam.FlipVertical,
			Rotation:       cam.Rotation,
			AspectRatio:    cam.AspectRatio,
			HasStream:      len(streamCandidates) > 0,
			HasSnapshot:    len(snapCandidates) > 0,
			SourceURL:      cam.StreamURL,
		}
		if dc.SourceURL == "" {
			dc.SourceURL = cam.SnapshotURL
		}
		if dc.HasStream {
			dc.StreamURL = fmt.Sprintf("/api/v1/devices/%s/camera/stream?cam=%s", url.PathEscape(dev.ID), url.QueryEscape(cam.UID))
		}
		if dc.HasSnapshot {
			dc.SnapshotURL = fmt.Sprintf("/api/v1/devices/%s/camera/snapshot?cam=%s", url.PathEscape(dev.ID), url.QueryEscape(cam.UID))
		}
		state.Cameras = append(state.Cameras, dc)
	}
	return state, nil
}

func selectCameraByID(cams []discovery.MoonrakerWebcam, camID string) (discovery.MoonrakerWebcam, bool) {
	if len(cams) == 0 {
		return discovery.MoonrakerWebcam{}, false
	}
	target := strings.TrimSpace(camID)
	if target == "" {
		for _, c := range cams {
			if c.Enabled {
				return c, true
			}
		}
		return cams[0], true
	}
	for _, c := range cams {
		if c.UID == target || strings.EqualFold(c.Name, target) {
			return c, true
		}
	}
	return discovery.MoonrakerWebcam{}, false
}

// OpenCameraStream opens an upstream MJPEG/HTTP camera stream for the given device and camera ID.
// Caller is responsible for closing resp.Body.
func (s *Service) OpenCameraStream(ctx context.Context, deviceID, camID string) (*http.Response, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	tryOpen := func(useCache bool) (*http.Response, error) {
		activeBase, cams, err := s.resolveDeviceWebcams(ctx, dev, useCache)
		if err != nil {
			return nil, err
		}
		cam, ok := selectCameraByID(cams, camID)
		if !ok {
			return nil, fmt.Errorf("camera %q not found", camID)
		}
		candidates := discovery.ResolveDeviceCameraURLs(dev, activeBase, cam.StreamURL)
		if len(candidates) == 0 {
			return nil, fmt.Errorf("camera %q has no valid stream url", cam.Name)
		}

		client := discovery.NewCameraStreamClient()
		var lastErr error
		for _, targetURL := range candidates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
			if err != nil {
				lastErr = err
				continue
			}
			resp, err := client.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				lastErr = err
				continue
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp, nil
			}
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("upstream camera stream HTTP %d", resp.StatusCode)
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("camera stream unreachable")
		}
		return nil, lastErr
	}

	resp, err := tryOpen(true)
	if err == nil || ctx.Err() != nil {
		return resp, err
	}
	s.invalidateCameraCache(dev.ID)
	return tryOpen(false)
}

// FetchCameraSnapshot fetches a single JPEG/PNG frame from the device's camera.
func (s *Service) FetchCameraSnapshot(ctx context.Context, deviceID, camID string) ([]byte, string, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, "", err
	}

	tryFetch := func(useCache bool) ([]byte, string, error) {
		activeBase, cams, err := s.resolveDeviceWebcams(ctx, dev, useCache)
		if err != nil {
			return nil, "", err
		}
		cam, ok := selectCameraByID(cams, camID)
		if !ok {
			return nil, "", fmt.Errorf("camera %q not found", camID)
		}
		candidates := discovery.ResolveDeviceCameraURLs(dev, activeBase, cam.SnapshotURL)
		if len(candidates) == 0 {
			return nil, "", fmt.Errorf("camera %q has no valid snapshot url", cam.Name)
		}

		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		client := discovery.NewCameraSnapshotClient(5 * time.Second)

		var lastErr error
		for _, targetURL := range candidates {
			if reqCtx.Err() != nil {
				return nil, "", reqCtx.Err()
			}
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
			if err != nil {
				lastErr = err
				continue
			}
			resp, err := client.Do(req)
			if err != nil {
				if reqCtx.Err() != nil {
					return nil, "", reqCtx.Err()
				}
				lastErr = err
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
			ct := resp.Header.Get("Content-Type")
			_ = resp.Body.Close()
			if readErr != nil {
				lastErr = readErr
				continue
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				lastErr = fmt.Errorf("upstream snapshot HTTP %d", resp.StatusCode)
				continue
			}
			if ct == "" {
				ct = "image/jpeg"
			}
			return data, ct, nil
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("camera snapshot unreachable")
		}
		return nil, "", lastErr
	}

	data, ct, err := tryFetch(true)
	if err == nil || ctx.Err() != nil {
		return data, ct, err
	}
	s.invalidateCameraCache(dev.ID)
	return tryFetch(false)
}
