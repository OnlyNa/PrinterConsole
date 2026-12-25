package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleListDeviceCameras(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	state, err := s.svc.GetDeviceCameras(r.Context(), id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

const cameraStreamReadIdleTimeout = 15 * time.Second

func (s *Server) handleDeviceCameraStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	camID := strings.TrimSpace(r.URL.Query().Get("cam"))

	resp, err := s.svc.OpenCameraStream(r.Context(), id, camID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "multipart/x-mixed-replace; boundary=frame"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)

	// Close upstream body immediately when either the client disconnects or
	// the upstream stalls without sending any bytes for cameraStreamReadIdleTimeout.
	done := make(chan struct{})
	defer close(done)
	idleTimer := time.AfterFunc(cameraStreamReadIdleTimeout, func() {
		_ = resp.Body.Close()
	})
	defer idleTimer.Stop()
	go func() {
		select {
		case <-r.Context().Done():
			_ = resp.Body.Close()
		case <-done:
		}
	}()

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			idleTimer.Reset(cameraStreamReadIdleTimeout)
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if readErr != io.EOF {
				return
			}
			return
		}
	}
}

func (s *Server) handleDeviceCameraSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	camID := strings.TrimSpace(r.URL.Query().Get("cam"))
	download := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")

	data, contentType, err := s.svc.FetchCameraSnapshot(r.Context(), id, camID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	if download {
		ext := "jpg"
		if strings.Contains(strings.ToLower(contentType), "png") {
			ext = "png"
		}
		filename := fmt.Sprintf("camera-%s-%s.%s", id, time.Now().Format("20060102-150405"), ext)
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
