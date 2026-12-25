package firmware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"printer-console/internal/audit"
	"printer-console/internal/device"
	"printer-console/internal/monitor"
	"printer-console/internal/security"
	"printer-console/internal/ssh"
	"printer-console/internal/storage"
)

type Options struct {
	Concurrency int  `json:"concurrency"`
	Reinstall   bool `json:"allow_reinstall"`
	Downgrade   bool `json:"allow_downgrade"`
	Reboot      bool `json:"auto_reboot"`
}

func Defaults() Options { return Options{Reinstall: true, Downgrade: true, Reboot: true} }

type Request struct {
	Options
	PackageID string   `json:"package_id"`
	Devices   []string `json:"devices"`
}

type Row struct {
	Info
	ID       string    `json:"device_id"`
	Job      string    `json:"job"`
	Name     string    `json:"name"`
	Host     string    `json:"host"`
	Action   string    `json:"action"`
	State    string    `json:"state"`
	Message  string    `json:"message"`
	Progress int       `json:"progress"`
	Speed    float64   `json:"speed"`
	Logs     []string  `json:"logs"`
	Started  time.Time `json:"started"`
	RebootAt time.Time `json:"reboot_at"`
}

type Task struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Package Package   `json:"package"`
	Options
	Rows []Row `json:"rows"`
}

type record struct {
	TaskID string
	Header *Task `json:",omitempty"`
	Row    *Row  `json:",omitempty"`
}

type execution struct {
	cancel context.CancelFunc
}

type Manager struct {
	ctx         context.Context
	db          *storage.Store
	secrets     *security.SecretStore
	hub         *monitor.Hub
	audit       *audit.Logger
	dir         string
	remote      transport
	revoke      func(string)
	mu          sync.Mutex
	packages    map[string]Package
	previews    map[string]*Task
	tasks       map[string]*Task
	active      map[string]*execution
	busyMu      sync.RWMutex
	busyDevices map[string]bool
	wg          sync.WaitGroup
	initErr     error
	pending     string
	poll        time.Duration
}

const passwordKey = "firmware.installer.password"

func New(ctx context.Context, dir string, db *storage.Store, secrets *security.SecretStore, hub *monitor.Hub, logger *audit.Logger, sshRemote *ssh.Manager, revoke func(string)) *Manager {
	m := &Manager{
		ctx: ctx, db: db, secrets: secrets, hub: hub, audit: logger,
		dir: filepath.Join(dir, "firmware"), remote: remote{sshRemote}, revoke: revoke,
		packages: make(map[string]Package), previews: make(map[string]*Task),
		tasks: make(map[string]*Task), active: make(map[string]*execution),
		busyDevices: make(map[string]bool), poll: 3 * time.Second,
	}
	m.initErr = m.restore()
	if m.initErr == nil {
		m.pruneCache()
	}
	return m
}

func (m *Manager) save(id string, t *Task, row *Row) error {
	deviceID := ""
	if row != nil {
		deviceID = row.ID
	}
	data, err := json.Marshal(record{id, t, row})
	if err != nil {
		return err
	}
	return m.db.SaveFirmware(context.Background(), id, deviceID, data)
}

func (m *Manager) restore() error {
	list, e := m.db.FirmwareRecords(m.ctx)
	if e != nil {
		return e
	}
	for _, b := range list {
		var r record
		if json.Unmarshal(b, &r) != nil {
			return errors.New("无法恢复固件任务")
		}
		if r.Header != nil {
			m.tasks[r.TaskID] = r.Header
			p := r.Header.Package
			if _, err := uuid.Parse(p.ID); err == nil && len(p.ID) == 36 {
				if f, e := os.Stat(m.file(p.ID)); e == nil && f.Size() == p.Size {
					m.packages[p.ID] = p
				}
			}
			continue
		}
		t := m.tasks[r.TaskID]
		if t == nil || r.Row == nil {
			return errors.New("固件任务记录不完整")
		}
		row := *r.Row
		if row.State == "queued" || row.State == "upload" || row.State == "verify" {
			row.State = "interrupted"
			row.Message = "程序已重启，请重新预检并确认"
		}
		t.Rows = append(t.Rows, row)
	}
	m.rebuildBusyLocked()
	return nil
}

func (m *Manager) Recover() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.initErr != nil {
		return
	}
	for _, t := range m.tasks {
		for i := range t.Rows {
			r := &t.Rows[i]
			if r.State == "install" || r.State == "reboot" {
				m.spawn(t, i, nil, "", true)
			}
		}
	}
}

func (m *Manager) Wait() { m.wg.Wait() }

func (m *Manager) HasPassword() (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := m.secrets.Get(passwordKey)
	return v != "", m.pending != ""
}

func (m *Manager) Credential(value string, clear bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.active) > 0 {
		return errors.New("任务进行中，请稍后修改密码")
	}
	if clear {
		m.pending = ""
		return m.secrets.Delete(passwordKey)
	}
	if value == "" || strings.ContainsAny(value, "\x00\r\n") || len(value) > 1024 {
		return errors.New("安装密码无效")
	}
	m.pending = value
	return nil
}

func (m *Manager) validated(secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != "" && m.pending == secret {
		if err := m.secrets.Set(passwordKey, secret); err != nil {
			return errors.New("无法保存安装凭据")
		}
		m.pending = ""
	}
	return nil
}

func (m *Manager) Busy(id string) bool {
	if m == nil {
		return false
	}
	m.busyMu.RLock()
	busy := m.busyDevices[id]
	m.busyMu.RUnlock()
	return busy
}

func (m *Manager) busy(id string) bool {
	if m.active[id] != nil {
		return true
	}
	for _, t := range m.tasks {
		for _, r := range t.Rows {
			if r.ID == id && (r.State == "unknown" || r.State == "waiting") {
				return true
			}
		}
	}
	return false
}

func (m *Manager) syncBusyLocked(id string) {
	isBusy := m.busy(id)
	m.busyMu.Lock()
	if isBusy {
		m.busyDevices[id] = true
	} else {
		delete(m.busyDevices, id)
	}
	m.busyMu.Unlock()
}

func (m *Manager) rebuildBusyLocked() {
	next := make(map[string]bool)
	for id := range m.active {
		next[id] = true
	}
	for _, t := range m.tasks {
		for _, r := range t.Rows {
			if r.State == "unknown" || r.State == "waiting" {
				next[r.ID] = true
			}
		}
	}
	m.busyMu.Lock()
	m.busyDevices = next
	m.busyMu.Unlock()
}

func model(name string) string {
	switch strings.ToLower(strings.Join(strings.Fields(name), "")) {
	case "fibreseeker3", "fibreseek3", "fs3":
		return "FS3"
	case "fibreseeker3pro", "fibreseek3pro", "fs3pro":
		return "FS3 PRO"
	}
	return ""
}

func classify(r *Row, p Package, o Options) error {
	if r.Identity == "" || r.Boot == "" {
		return errors.New("缺少设备身份")
	}
	if !slices.Contains(p.Models, model(r.Model)) {
		return errors.New("机型不兼容")
	}
	if r.HW < p.MinHW {
		return errors.New("主板硬件版本过低")
	}
	if r.Free < p.Size+p.Expanded+256<<20 {
		return errors.New("存储空间不足")
	}
	op, err := operation(r.Current, p.Version)
	if err != nil {
		return err
	}
	r.Action = op
	if op == "降级" && !o.Downgrade || op == "重刷" && !o.Reinstall {
		return fmt.Errorf("未开启%s", op)
	}
	return nil
}

func (m *Manager) probe(ctx context.Context, d *device.Device, r *Row, p Package, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	rep, e := m.remote.call(ctx, d, "check", *r, p, "")
	if e != nil {
		return e
	}
	r.Info = rep.Info
	if d.HardwareSN != "" && d.HardwareSN != r.Serial {
		return errors.New("序列号与设备记录不一致")
	}
	return classify(r, p, o)
}

func (m *Manager) Precheck(ctx context.Context, in Request) (*Task, error) {
	m.mu.Lock()
	p, ok := m.packages[in.PackageID]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("本地固件缓存已失效，请重新选择固件")
	}
	if len(in.Devices) == 0 || in.Concurrency < 0 {
		return nil, errors.New("请检查设备和并发设置")
	}
	if _, err := os.Stat(m.file(p.ID)); err != nil {
		return nil, errors.New("本地固件不存在，请重新选择固件")
	}
	t := &Task{ID: uuid.NewString(), Created: time.Now(), Options: in.Options, Package: p}
	ids := map[string]bool{}
	for _, id := range in.Devices {
		if ids[id] {
			continue
		}
		ids[id] = true
		if id == "" || strings.ContainsRune(id, 0) {
			return nil, errors.New("设备 ID 无效")
		}
		t.Rows = append(t.Rows, Row{ID: id, Job: uuid.NewString(), State: "skipped"})
	}
	var wg sync.WaitGroup
	for i := range t.Rows {
		r := &t.Rows[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, e := m.db.GetDevice(ctx, r.ID)
			if e != nil {
				r.Message = "设备不存在"
				return
			}
			r.Name = d.Name
			r.Host = d.Host
			if m.Busy(r.ID) {
				r.Message = "有未完成的升级任务"
				return
			}
			if e = m.probe(ctx, d, r, p, in.Options); e != nil {
				r.Message = e.Error()
				return
			}
			r.State = "ready"
			r.Message = "可执行"
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range t.Rows {
		r := &t.Rows[i]
		if r.State != "ready" {
			continue
		}
		key := "id:" + r.Identity
		if r.Serial != "" {
			key = "sn:" + r.Serial
		}
		if seen[key] {
			r.State = "skipped"
			r.Message = "重复设备"
			continue
		}
		seen[key] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, old := range m.previews {
		if time.Since(old.Created) > 15*time.Minute {
			delete(m.previews, id)
		}
	}
	m.previews[t.ID] = t
	return snapshot(t), nil
}

func snapshot(t *Task) *Task {
	s := *t
	s.Rows = slices.Clone(t.Rows)
	for i := range s.Rows {
		s.Rows[i].Logs = slices.Clone(s.Rows[i].Logs)
	}
	return &s
}

func (m *Manager) Tasks(id string) []*Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := []*Task{}
	for _, t := range m.tasks {
		if id == "" || id == t.ID {
			list = append(list, snapshot(t))
		}
	}
	slices.SortFunc(list, func(a, b *Task) int { return b.Created.Compare(a.Created) })
	return list
}

func (m *Manager) Start(preview string) (*Task, error) {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return nil, m.ctx.Err()
	}
	if m.initErr != nil {
		m.mu.Unlock()
		return nil, m.initErr
	}
	t := m.previews[preview]
	if t == nil || time.Since(t.Created) > 15*time.Minute {
		m.mu.Unlock()
		return nil, errors.New("预检查已过期或已执行，请重新检查")
	}
	secret := m.pending
	if secret == "" {
		secret, _ = m.secrets.Get(passwordKey)
	}
	if secret == "" {
		m.mu.Unlock()
		return nil, errors.New("请先提供固件安装密码")
	}
	count := 0
	occupied := map[string]bool{}
	for _, prev := range m.tasks {
		for _, v := range prev.Rows {
			if v.Serial != "" && (m.active[v.ID] != nil || v.State == "waiting" || v.State == "unknown") {
				occupied[v.Serial] = true
			}
		}
	}
	for _, r := range t.Rows {
		if r.State != "ready" {
			continue
		}
		if m.busy(r.ID) {
			m.mu.Unlock()
			return nil, errors.New("设备有其他升级任务，请重新检查")
		}
		if r.Serial != "" && occupied[r.Serial] {
			m.mu.Unlock()
			return nil, errors.New("同一序列号已有升级任务")
		}
		count++
	}
	if count == 0 {
		m.mu.Unlock()
		return nil, errors.New("没有可执行的设备")
	}
	delete(m.previews, preview)
	header := *t
	header.Rows = nil
	if e := m.save(t.ID, &header, nil); e != nil {
		m.mu.Unlock()
		return nil, e
	}
	for i := range t.Rows {
		r := &t.Rows[i]
		if r.State == "ready" {
			r.State = "queued"
			r.Message = "等待执行"
		}
		if e := m.save(t.ID, nil, r); e != nil {
			m.mu.Unlock()
			return nil, e
		}
	}
	m.tasks[t.ID] = t
	var slots chan struct{}
	if t.Concurrency > 0 && t.Concurrency < count {
		slots = make(chan struct{}, t.Concurrency)
	}
	for i, r := range t.Rows {
		if r.State == "queued" {
			m.spawn(t, i, slots, secret, false)
		}
	}
	snap := snapshot(t)
	auditSummary := fmt.Sprintf("%s %s %s devices=%d", t.ID, t.Package.Name, t.Package.SHA, count)
	m.mu.Unlock()

	m.audit.Record(m.ctx, storage.AuditRecord{ActorType: "web", Action: "firmware.start", ParamsSummary: auditSummary, Result: "ok"})
	return snap, nil
}

func (m *Manager) Cancel(id, deviceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[id]
	if t == nil {
		return errors.New("任务不存在")
	}
	for _, r := range t.Rows {
		if deviceID != "" && deviceID != r.ID {
			continue
		}
		if r.State == "queued" || r.State == "upload" || r.State == "verify" {
			if a := m.active[r.ID]; a != nil {
				a.cancel()
			}
		}
	}
	return nil
}

func (m *Manager) Recheck(id, deviceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[id]
	if t == nil {
		return errors.New("任务不存在")
	}
	for i, r := range t.Rows {
		if deviceID != r.ID || m.active[r.ID] != nil || m.ctx.Err() != nil {
			continue
		}
		if r.State == "unknown" || r.State == "waiting" {
			if !r.RebootAt.IsZero() {
				t.Rows[i].State = "reboot"
			} else {
				t.Rows[i].State = "install"
			}
			m.spawn(t, i, nil, "", true)
			return nil
		}
	}
	return errors.New("仅可复核待确认或待重启的设备")
}
