package monitor

import (
	"encoding/json"
	"sync"
	"time"

	"printer-console/internal/device"
)

// Event is pushed over WS /ws/v1/events to keep the web UI synchronized.
type Event struct {
	Type      string    `json:"type"`
	DeviceID  string    `json:"device_id,omitempty"`
	Payload   any       `json:"payload,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// Hub maintains per-device multi-layer statuses and broadcasts updates to
// connected UI event WebSocket subscribers without blocking writers.
type Hub struct {
	mu       sync.RWMutex
	statuses map[string]*device.DeviceStatus
	subs     map[chan []byte]struct{}
}

func NewHub() *Hub {
	return &Hub{
		statuses: make(map[string]*device.DeviceStatus),
		subs:     make(map[chan []byte]struct{}),
	}
}

func (h *Hub) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) GetStatus(deviceID string) device.DeviceStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if st, ok := h.statuses[deviceID]; ok {
		cp := *st
		return cp
	}
	return device.DeviceStatus{
		DeviceID:       deviceID,
		DiscoveryState: device.DiscoveryNotDiscovered,
		Reachability:   device.ReachabilityUnknown,
		NetworkState:   device.ReachabilityUnknown,
		SSHState:       device.SSHDisconnected,
		VNCState:       device.VNCUnknown,
		StreamState:    device.StreamIdle,
		ControlMode:    device.ControlReadOnly,
		SummaryStatus:  "UNKNOWN",
		UpdatedAt:      time.Now().UTC(),
	}
}

func (h *Hub) AllStatuses() map[string]device.DeviceStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]device.DeviceStatus, len(h.statuses))
	for id, st := range h.statuses {
		out[id] = *st
	}
	return out
}

func (h *Hub) UpdateStatus(deviceID string, fn func(*device.DeviceStatus)) device.DeviceStatus {
	h.mu.Lock()
	st, ok := h.statuses[deviceID]
	if !ok {
		st = &device.DeviceStatus{
			DeviceID:       deviceID,
			DiscoveryState: device.DiscoveryNotDiscovered,
			Reachability:   device.ReachabilityUnknown,
			NetworkState:   device.ReachabilityUnknown,
			SSHState:       device.SSHDisconnected,
			VNCState:       device.VNCUnknown,
			StreamState:    device.StreamIdle,
			ControlMode:    device.ControlReadOnly,
		}
		h.statuses[deviceID] = st
	}
	fn(st)
	st.NetworkState = st.Reachability
	st.UpdatedAt = time.Now().UTC()
	st.SummaryStatus = st.ComputeSummary()
	cp := *st
	h.mu.Unlock()

	h.Broadcast(Event{
		Type:      "device.status",
		DeviceID:  deviceID,
		Payload:   cp,
		Timestamp: cp.UpdatedAt,
	})
	return cp
}

func (h *Hub) DeleteDevice(deviceID string) {
	h.mu.Lock()
	delete(h.statuses, deviceID)
	h.mu.Unlock()
	h.Broadcast(Event{
		Type:      "device.deleted",
		DeviceID:  deviceID,
		Timestamp: time.Now().UTC(),
	})
}

func (h *Hub) Broadcast(ev Event) {
	h.mu.RLock()
	if len(h.subs) == 0 {
		h.mu.RUnlock()
		return
	}
	h.mu.RUnlock()

	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	h.mu.RLock()
	for ch := range h.subs {
		select {
		case ch <- data:
		default:
			// Drop oldest backpressure event on slow subscriber rather than stalling state machine.
		}
	}
	h.mu.RUnlock()
}
