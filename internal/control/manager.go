package control

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"printer-console/internal/audit"
	"printer-console/internal/device"
	"printer-console/internal/storage"
)

var (
	ErrControlBusy   = errors.New("device control is already held by another session")
	ErrControlDenied = errors.New("ai control is not authorized for this device")
	ErrLeaseInvalid  = errors.New("control lease is missing, expired, or does not match session")
	ErrHumanPriority = errors.New("control is held by human operator")
)

type OwnerType string

const (
	OwnerWeb OwnerType = "web"
	OwnerMCP OwnerType = "mcp"
)

// Lease represents an exclusive write-control grant for a single device.
type Lease struct {
	LeaseID        string    `json:"lease_id"`
	DeviceID       string    `json:"device_id"`
	OwnerType      OwnerType `json:"owner_type"`
	OwnerSessionID string    `json:"owner_session_id"`
	ClientID       string    `json:"client_id"`
	AcquiredAt     time.Time `json:"acquired_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

func (l *Lease) Summary() *device.ControlLeaseSummary {
	if l == nil {
		return nil
	}
	return &device.ControlLeaseSummary{
		LeaseID:        l.LeaseID,
		OwnerType:      string(l.OwnerType),
		OwnerSessionID: l.OwnerSessionID,
		ClientID:       l.ClientID,
		AcquiredAt:     l.AcquiredAt,
		ExpiresAt:      l.ExpiresAt,
	}
}

// RevokeHook is invoked synchronously when a lease is released, expired, or revoked,
// allowing the WebSocket proxy or RFB client to immediately block subsequent inputs
// and release any pressed keys/mouse buttons.
type RevokeHook func(lease Lease, reason string)

// Manager coordinates exclusive per-device write leases across Web and MCP sessions.
// 统一控制权管理器：Web 和 MCP 共用同一租约状态，保证人工操作优先于 AI，
// 并在撤销、过期或断线时立即触发回调释放按下状态并阻断后续输入。
type Manager struct {
	mu       sync.RWMutex
	leases   map[string]*Lease // deviceID -> active Lease
	hooks    map[string]RevokeHook
	ttl      time.Duration
	audit    *audit.Logger
	onChange func(deviceID string)
	stopCh   chan struct{}
	stopOnce sync.Once
}

func NewManager(ttl time.Duration, auditLogger *audit.Logger, onChange func(deviceID string)) *Manager {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	m := &Manager{
		leases:   make(map[string]*Lease),
		hooks:    make(map[string]RevokeHook),
		ttl:      ttl,
		audit:    auditLogger,
		onChange: onChange,
		stopCh:   make(chan struct{}),
	}
	go m.reapLoop()
	return m
}

func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.mu.Lock()
	var revoked []Lease
	for devID, l := range m.leases {
		revoked = append(revoked, *l)
		delete(m.leases, devID)
	}
	hooks := make([]RevokeHook, 0, len(m.hooks))
	for _, h := range m.hooks {
		hooks = append(hooks, h)
	}
	m.mu.Unlock()

	for _, l := range revoked {
		for _, h := range hooks {
			h(l, "server shutdown")
		}
	}
}

// RegisterRevokeHook registers a callback invoked on lease release/revoke/expiry.
func (m *Manager) RegisterRevokeHook(id string, hook RevokeHook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks[id] = hook
}

func (m *Manager) reapLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reapExpired()
		}
	}
}

func (m *Manager) reapExpired() {
	now := time.Now().UTC()
	m.mu.Lock()
	var expired []Lease
	for devID, l := range m.leases {
		if now.After(l.ExpiresAt) {
			expired = append(expired, *l)
			delete(m.leases, devID)
		}
	}
	hooks := m.copyHooksLocked()
	m.mu.Unlock()

	for _, l := range expired {
		m.recordAudit(string(l.OwnerType), l.ClientID, l.DeviceID, l.LeaseID, "control.expire", "", "ok", "")
		for _, h := range hooks {
			h(l, "lease expired")
		}
		m.notifyChange(l.DeviceID)
	}
}

func (m *Manager) copyHooksLocked() []RevokeHook {
	out := make([]RevokeHook, 0, len(m.hooks))
	for _, h := range m.hooks {
		out = append(out, h)
	}
	return out
}

func (m *Manager) notifyChange(deviceID string) {
	if m.onChange != nil {
		m.onChange(deviceID)
	}
}

// Acquire grants an exclusive control lease for a device.
// For MCP callers, aiMode MUST be INTERACTIVE.
// For Web callers, takeover=true allows a human operator to preempt an AI lease.
func (m *Manager) Acquire(ctx context.Context, dev *device.Device, ownerType OwnerType, sessionID, clientID string, takeover bool) (*Lease, error) {
	if dev == nil {
		return nil, fmt.Errorf("device is required")
	}
	if sessionID == "" {
		return nil, fmt.Errorf("session_id is required")
	}
	if clientID == "" {
		clientID = sessionID
	}

	if ownerType == OwnerMCP && dev.AIMode != device.AIInteractive {
		m.recordAudit(string(ownerType), clientID, dev.ID, "", "control.acquire", fmt.Sprintf("ai_mode=%s", dev.AIMode), "denied", ErrControlDenied.Error())
		return nil, fmt.Errorf("%w (current ai_mode=%s)", ErrControlDenied, dev.AIMode)
	}

	now := time.Now().UTC()
	var preempted *Lease
	var hooks []RevokeHook

	m.mu.Lock()
	existing := m.leases[dev.ID]
	if existing != nil && now.After(existing.ExpiresAt) {
		tmp := *existing
		preempted = &tmp
		delete(m.leases, dev.ID)
		existing = nil
	}

	if existing != nil {
		// Idempotent renewal if same authenticated session already holds the lease.
		if existing.OwnerType == ownerType && existing.OwnerSessionID == sessionID {
			existing.ExpiresAt = now.Add(m.ttl)
			cp := *existing
			m.mu.Unlock()
			return &cp, nil
		}
		if ownerType == OwnerMCP {
			m.mu.Unlock()
			err := ErrControlBusy
			if existing.OwnerType == OwnerWeb {
				err = ErrHumanPriority
			}
			m.recordAudit(string(ownerType), clientID, dev.ID, "", "control.acquire", "", "denied", err.Error())
			return nil, err
		}
		// Web operator: can preempt AI automatically or another web session if takeover=true.
		if existing.OwnerType == OwnerMCP || takeover {
			tmp := *existing
			preempted = &tmp
			delete(m.leases, dev.ID)
		} else {
			m.mu.Unlock()
			m.recordAudit(string(ownerType), clientID, dev.ID, "", "control.acquire", "", "denied", ErrControlBusy.Error())
			return nil, ErrControlBusy
		}
	}

	lease := &Lease{
		LeaseID:        "lease-" + uuid.NewString()[:12],
		DeviceID:       dev.ID,
		OwnerType:      ownerType,
		OwnerSessionID: sessionID,
		ClientID:       clientID,
		AcquiredAt:     now,
		ExpiresAt:      now.Add(m.ttl),
	}
	m.leases[dev.ID] = lease
	if preempted != nil {
		hooks = m.copyHooksLocked()
	}
	cp := *lease
	m.mu.Unlock()

	if preempted != nil {
		m.recordAudit(string(ownerType), clientID, dev.ID, preempted.LeaseID, "control.preempt", fmt.Sprintf("preempted_owner=%s", preempted.ClientID), "ok", "")
		for _, h := range hooks {
			h(*preempted, "preempted by human takeover")
		}
	}
	m.recordAudit(string(ownerType), clientID, dev.ID, cp.LeaseID, "control.acquire", "", "ok", "")
	m.notifyChange(dev.ID)
	return &cp, nil
}

// Release releases a lease held by the specified session.
func (m *Manager) Release(deviceID, leaseID string, ownerType OwnerType, sessionID string) error {
	m.mu.Lock()
	existing := m.leases[deviceID]
	if existing == nil {
		m.mu.Unlock()
		return nil
	}
	if leaseID != "" && existing.LeaseID != leaseID {
		m.mu.Unlock()
		return ErrLeaseInvalid
	}
	if existing.OwnerType != ownerType || existing.OwnerSessionID != sessionID {
		m.mu.Unlock()
		return ErrLeaseInvalid
	}
	revoked := *existing
	delete(m.leases, deviceID)
	hooks := m.copyHooksLocked()
	m.mu.Unlock()

	for _, h := range hooks {
		h(revoked, "released by owner")
	}
	m.recordAudit(string(ownerType), revoked.ClientID, deviceID, revoked.LeaseID, "control.release", "", "ok", "")
	m.notifyChange(deviceID)
	return nil
}

// Revoke forcibly revokes any active control lease on the device (e.g., human revoke or AI mode downgrade).
func (m *Manager) Revoke(deviceID, actorClientID, reason string) bool {
	m.mu.Lock()
	existing := m.leases[deviceID]
	if existing == nil {
		m.mu.Unlock()
		return false
	}
	revoked := *existing
	delete(m.leases, deviceID)
	hooks := m.copyHooksLocked()
	m.mu.Unlock()

	for _, h := range hooks {
		h(revoked, reason)
	}
	m.recordAudit("web", actorClientID, deviceID, revoked.LeaseID, "control.revoke", fmt.Sprintf("reason=%s", reason), "ok", "")
	m.notifyChange(deviceID)
	return true
}

// ReleaseBySession releases all leases belonging to a disconnected WebSocket or MCP session.
func (m *Manager) ReleaseBySession(sessionID, reason string) {
	if sessionID == "" {
		return
	}
	m.mu.Lock()
	var released []Lease
	for devID, l := range m.leases {
		if l.OwnerSessionID == sessionID {
			released = append(released, *l)
			delete(m.leases, devID)
		}
	}
	hooks := m.copyHooksLocked()
	m.mu.Unlock()

	for _, l := range released {
		for _, h := range hooks {
			h(l, reason)
		}
		m.recordAudit(string(l.OwnerType), l.ClientID, l.DeviceID, l.LeaseID, "control.disconnect_release", fmt.Sprintf("reason=%s", reason), "ok", "")
		m.notifyChange(l.DeviceID)
	}
}

// AuthorizeSession checks whether the given authenticated session currently owns
// an unexpired write lease (and for MCP, whether ai_mode is still INTERACTIVE).
// On valid access, it slides the lease expiration forward.
func (m *Manager) AuthorizeSession(dev *device.Device, leaseID string, ownerType OwnerType, sessionID string) (*Lease, error) {
	if dev == nil {
		return nil, fmt.Errorf("device is required")
	}
	if ownerType == OwnerMCP && dev.AIMode != device.AIInteractive {
		m.Revoke(dev.ID, "system", "ai_mode no longer INTERACTIVE")
		return nil, ErrControlDenied
	}

	now := time.Now().UTC()
	m.mu.Lock()
	existing := m.leases[dev.ID]
	if existing == nil {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	if now.After(existing.ExpiresAt) {
		expired := *existing
		delete(m.leases, dev.ID)
		hooks := m.copyHooksLocked()
		m.mu.Unlock()
		for _, h := range hooks {
			h(expired, "lease expired")
		}
		m.notifyChange(dev.ID)
		return nil, ErrLeaseInvalid
	}
	if existing.OwnerType != ownerType || existing.OwnerSessionID != sessionID {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	if leaseID != "" && existing.LeaseID != leaseID {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	existing.ExpiresAt = now.Add(m.ttl)
	cp := *existing
	m.mu.Unlock()
	return &cp, nil
}

// Renew extends an active lease held by the exact ownerType, sessionID, and leaseID.
// Unlike Acquire, Renew never creates or preempts a lease; expired, revoked, or stolen
// leases return ErrLeaseInvalid so a stale client heartbeat can never reclaim control.
func (m *Manager) Renew(deviceID, leaseID string, ownerType OwnerType, sessionID string) (*Lease, error) {
	if sessionID == "" {
		return nil, ErrLeaseInvalid
	}

	now := time.Now().UTC()
	m.mu.Lock()
	existing := m.leases[deviceID]
	if existing == nil {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	if now.After(existing.ExpiresAt) {
		expired := *existing
		delete(m.leases, deviceID)
		hooks := m.copyHooksLocked()
		m.mu.Unlock()
		m.recordAudit(string(expired.OwnerType), expired.ClientID, deviceID, expired.LeaseID, "control.expire", "", "ok", "")
		for _, h := range hooks {
			h(expired, "lease expired")
		}
		m.notifyChange(deviceID)
		return nil, ErrLeaseInvalid
	}
	if existing.OwnerType != ownerType || existing.OwnerSessionID != sessionID {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	if leaseID != "" && existing.LeaseID != leaseID {
		m.mu.Unlock()
		return nil, ErrLeaseInvalid
	}
	existing.ExpiresAt = now.Add(m.ttl)
	cp := *existing
	m.mu.Unlock()
	return &cp, nil
}

// HasSessionWriteLease checks quickly whether a WebSocket session currently holds
// the active write lease for a device. Used on every RFB input message in the gateway.
// Periodically slides expiration forward for active web inputs.
func (m *Manager) HasSessionWriteLease(deviceID, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	now := time.Now().UTC()
	m.mu.RLock()
	existing := m.leases[deviceID]
	ok := existing != nil && !now.After(existing.ExpiresAt) && existing.OwnerType == OwnerWeb && existing.OwnerSessionID == sessionID
	var shouldSlide bool
	if ok {
		slideThreshold := m.ttl / 4
		if slideThreshold > 10*time.Second {
			slideThreshold = 10 * time.Second
		}
		shouldSlide = existing.ExpiresAt.Sub(now) < m.ttl-slideThreshold
	}
	m.mu.RUnlock()

	if ok && shouldSlide {
		m.mu.Lock()
		cur := m.leases[deviceID]
		if cur != nil && !now.After(cur.ExpiresAt) && cur.OwnerType == OwnerWeb && cur.OwnerSessionID == sessionID {
			cur.ExpiresAt = now.Add(m.ttl)
		}
		m.mu.Unlock()
	}
	return ok
}

// GetLease returns a copy of the active lease for a device, if valid.
func (m *Manager) GetLease(deviceID string) *Lease {
	now := time.Now().UTC()
	m.mu.RLock()
	defer m.mu.RUnlock()
	existing := m.leases[deviceID]
	if existing == nil || now.After(existing.ExpiresAt) {
		return nil
	}
	cp := *existing
	return &cp
}

func (m *Manager) recordAudit(actorType, clientID, deviceID, leaseID, action, params, result, errMsg string) {
	if m.audit == nil {
		return
	}
	m.audit.Record(context.Background(), storage.AuditRecord{
		ActorType:     actorType,
		ClientID:      clientID,
		DeviceID:      deviceID,
		LeaseID:       leaseID,
		Action:        action,
		ParamsSummary: params,
		Result:        result,
		ErrorMsg:      errMsg,
	})
}
