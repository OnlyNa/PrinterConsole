package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"printer-console/internal/audit"
	"printer-console/internal/device"
	"printer-console/internal/monitor"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

const sampleName = "fibreseek-sk3-3.1.8.1224.383.fibrepack"

func archive(t *testing.T, files map[string]string) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range files {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(w, data); e != nil {
			t.Fatal(e)
		}
	}
	if e := z.Close(); e != nil {
		t.Fatal(e)
	}
	return b.String()
}

func fixture(t *testing.T, extra string) io.Reader {
	release := `{"version":"3.1.8.1224","project_name":"fibretouch-fs3","model":"Fibreseek 3","min_hw_version":2.1}`
	files := map[string]string{"release_info_en.json": release, "release_info_cn.json": release, "anisotouch": "a", "fibreseek-installer": "b"}
	for _, name := range components {
		files[name] = "data"
	}
	files[components[0]] = archive(t, map[string]string{"klipper_fs3/printer.cfg": "1", "klipper_fs3_pro/printer.cfg": "1"})
	if extra != "" {
		files[extra] = "bad"
	}
	return strings.NewReader(archive(t, files))
}

func TestPackage(t *testing.T) {
	m := &Manager{dir: t.TempDir(), packages: map[string]Package{}}
	for _, name := range []string{"fibretouch-factory.zero", "../bad", "/absolute", "bad\\name"} {
		if _, e := m.Upload(sampleName, fixture(t, name)); e == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	p, e := m.Upload(sampleName, fixture(t, ""))
	if e != nil || p.Build != "383" || len(p.Models) != 2 || p.MinHW != 2.1 || len(p.SHA) != 64 {
		t.Fatal(p, e)
	}
	if name := os.Getenv("PC_TEST_FIBREPACK"); name != "" {
		f, e := os.Open(name)
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		p, e = m.Upload(filepath.Base(name), f)
		if e != nil {
			t.Fatal(e)
		}
		t.Logf("real package %+v", p)
	}
}

func TestPolicy(t *testing.T) {
	o := Defaults()
	if !o.Reinstall || !o.Downgrade || !o.Reboot || o.Concurrency != 0 {
		t.Fatal(o)
	}
	p := Package{Version: "3.1.8.1224", Models: []string{"FS3 PRO"}, MinHW: 2.1}
	r := Row{Info: sampleInfo("abc")}
	for v, op := range map[string]string{"3.1.8.1224": "重刷", "3.1.10.1224": "降级", "3.1.7.2222": "升级"} {
		r.Current = v
		if e := classify(&r, p, o); e != nil || r.Action != op {
			t.Fatal(v, r, e)
		}
		if e := classify(&r, p, Options{}); (e == nil) != (op == "升级") {
			t.Fatal(op, e)
		}
	}
	for _, change := range []func(*Row){func(x *Row) { x.HW = 1.9 }, func(x *Row) { x.Free = 0 }, func(x *Row) { x.Model = "FS2" }, func(x *Row) { x.Identity = "" }, func(x *Row) { x.Boot = "" }} {
		x := r
		change(&x)
		if classify(&x, p, o) == nil {
			t.Fatal(x)
		}
	}
	noSN := r
	noSN.Serial = ""
	if e := classify(&noSN, p, o); e != nil {
		t.Fatal(e)
	}
}

func sampleInfo(id string) Info {
	return Info{Current: "3.1.8.1224", Model: "FibreSeeker 3 PRO", Serial: id, Boot: "old", Identity: "printer-" + id, HW: 2.2, Free: 8 << 30}
}

type simulated struct {
	sync.Mutex
	live, peak, launches, reboots, queries int
	gate                                   chan struct{}
	entered                                chan struct{}
	failure                                string
}

func (f *simulated) upload(ctx context.Context, d *device.Device, id, file string, size int64, progress func(int, float64)) error {
	f.Lock()
	f.live++
	if f.live > f.peak {
		f.peak = f.live
	}
	f.Unlock()
	defer func() { f.Lock(); f.live--; f.Unlock() }()
	progress(15, 4)
	if f.entered != nil {
		f.entered <- struct{}{}
	}
	if f.gate != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.gate:
		}
	}
	if f.failure == "upload" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (f *simulated) call(ctx context.Context, d *device.Device, mode string, row Row, p Package, password string) (response, error) {
	f.Lock()
	defer f.Unlock()
	if f.failure == mode && mode != "status" {
		return response{Error: "refused"}, errors.New("refused")
	}
	switch mode {
	case "check":
		return response{Info: sampleInfo(d.ID)}, nil
	case "prepare":
		return response{Validated: password == "private value"}, nil
	case "launch":
		f.launches++
		return response{Started: true}, nil
	case "status":
		f.queries++
		if f.failure == "offline" || f.failure == "reconnect" && f.queries == 1 {
			return response{}, errors.New("disconnected")
		}
		if f.failure == "status" {
			return response{Events: []int{0, 3, 6, 7}}, nil
		}
		if !row.RebootAt.IsZero() {
			return response{Info: Info{Boot: "new", Current: p.Version}, Ready: true}, nil
		}
		return response{Info: Info{Boot: "old"}, Events: []int{0, 1, 4, 5, 7}, Release: p.Version}, nil
	case "reboot":
		f.reboots++
	}
	return response{}, nil
}

func setup(t *testing.T, n int) (*Manager, *simulated, Request) {
	t.Helper()
	db, e := storage.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	vault, e := security.NewSecretStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := audit.NewLogger(db, slog.New(slog.NewTextHandler(io.Discard, nil)), 50000, 30)
	m := New(ctx, dir, db, vault, monitor.NewHub(), a, nil, func(string) {})
	f := &simulated{}
	m.remote = f
	m.poll = time.Millisecond
	t.Cleanup(func() { cancel(); m.Wait(); db.Close() })
	p, e := m.Upload(sampleName, fixture(t, ""))
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Credential("private value", false); e != nil {
		t.Fatal(e)
	}
	in := Request{Options: Defaults(), PackageID: p.ID}
	for i := 0; i < n; i++ {
		id := fmt.Sprint(i)
		if e = db.CreateDevice(ctx, &device.Device{ID: id, Name: id, Host: "sim-" + id}); e != nil {
			t.Fatal(e)
		}
		in.Devices = append(in.Devices, id)
	}
	return m, f, in
}

func start(t *testing.T, m *Manager, in Request) string {
	t.Helper()
	preview, e := m.Precheck(context.Background(), in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Start(preview.ID); e != nil {
		t.Fatal(e, preview.Rows[0])
	}
	if _, e = m.Start(preview.ID); e == nil {
		t.Fatal("reused preview")
	}
	return preview.ID
}

func TestConcurrency(t *testing.T) {
	for _, n := range []int{10, 50, 100, 3} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			total := n
			if n == 3 {
				total = 20
			}
			m, f, in := setup(t, total)
			if n == 3 {
				in.Concurrency = n
			}
			f.gate = make(chan struct{})
			f.entered = make(chan struct{}, total)
			id := start(t, m, in)
			for i := 0; i < n; i++ {
				select {
				case <-f.entered:
				case <-time.After(6 * time.Second):
					t.Fatal(i, "workers entered")
				}
			}
			close(f.gate)
			m.Wait()
			if f.peak != n || f.reboots != total || f.launches != total {
				t.Fatal(f.peak, f.reboots, f.launches)
			}
			for _, r := range m.Tasks(id)[0].Rows {
				if r.State != "done" || r.Progress != 100 {
					t.Fatal(r)
				}
			}
			records, _ := m.db.FirmwareRecords(context.Background())
			for _, b := range records {
				if bytes.Contains(b, []byte("private value")) {
					t.Fatal("secret persisted in task")
				}
			}
			saved, pending := m.HasPassword()
			if !saved || pending {
				t.Fatal("not saved")
			}
			if err := m.Credential("", true); err != nil {
				t.Fatal(err)
			}
			if saved, _ := m.HasPassword(); saved {
				t.Fatal("not removed")
			}
		})
	}
}

func TestFailureIsolation(t *testing.T) {
	for _, failure := range []string{"check", "upload", "prepare", "launch", "status", "reconnect", "wrong"} {
		t.Run(failure, func(t *testing.T) {
			m, f, in := setup(t, 1)
			f.failure = failure
			if failure == "check" {
				p, _ := m.Precheck(m.ctx, in)
				if p.Rows[0].State != "skipped" {
					t.Fatal(p)
				}
				return
			}
			if failure == "wrong" {
				m.Credential("wrong", false)
			}
			id := start(t, m, in)
			m.Wait()
			r := m.Tasks(id)[0].Rows[0]
			if failure == "reconnect" {
				if r.State != "done" || f.launches != 1 || f.reboots != 1 {
					t.Fatal(r)
				}
				return
			}
			if f.reboots != 0 || r.State != "failed" {
				t.Fatal(r)
			}
			if saved, _ := m.HasPassword(); saved && (failure == "prepare" || failure == "wrong") {
				t.Fatal("saved invalid password")
			}
		})
	}
}

func TestCancelAndRestore(t *testing.T) {
	m, f, in := setup(t, 2)
	in.Concurrency = 1
	f.gate = make(chan struct{})
	f.entered = make(chan struct{}, 2)
	id := start(t, m, in)
	<-f.entered
	m.Cancel(id, "")
	m.Wait()
	if f.launches != 0 {
		t.Fatal("installed after cancellation")
	}
	task := m.Tasks(id)[0]
	r := task.Rows[0]
	r.State = "install"
	r.Started = time.Now().Add(-21 * time.Minute)
	if e := m.save(id, nil, &r); e != nil {
		t.Fatal(e)
	}
	recovered := New(m.ctx, t.TempDir(), m.db, m.secrets, m.hub, m.audit, nil, func(string) {})
	recovered.remote = f
	recovered.poll = time.Millisecond
	recovered.Recover()
	recovered.Wait()
	if f.launches != 0 || f.reboots != 0 || recovered.Tasks(id)[0].Rows[0].State != "waiting" {
		t.Fatal("unsafe replay")
	}
	if data, e := json.Marshal(recovered.Tasks(id)); e != nil || bytes.Contains(data, []byte("private value")) {
		t.Fatal(e)
	}
}

func TestPhase(t *testing.T) {
	for _, list := range [][]int{{5, 7}, {0, 5}, {0, 0, 5, 7}, {0, 6, 5, 7}, {0, 7}} {
		if p, _ := phase(response{Events: list}); p == 95 {
			t.Fatal(list)
		}
	}
}

func TestMissingReplyAndCacheRecovery(t *testing.T) {
	m, f, in := setup(t, 1)
	in.Reboot = false
	id := start(t, m, in)
	m.Wait()
	if f.reboots != 0 || m.Tasks(id)[0].Rows[0].State != "waiting" {
		t.Fatal("manual reboot ignored")
	}
	recovered := New(m.ctx, filepath.Dir(m.dir), m.db, m.secrets, m.hub, m.audit, nil, func(string) {})
	if _, ok := recovered.packages[in.PackageID]; !ok {
		t.Fatal("lost cached package")
	}
	task := recovered.tasks[id]
	r := task.Rows[0]
	r.State = "install"
	r.Started = time.Now().Add(-21 * time.Minute)
	f.failure = "offline"
	recovered.remote = f
	w := worker{Manager: recovered, t: task, row: r, ctx: m.ctx, d: &device.Device{ID: r.ID}}
	w.watch(false)
	if task.Rows[0].State != "unknown" || f.reboots != 0 {
		t.Fatal("timeout treated as completed")
	}
	f.failure = ""
	if e := recovered.Recheck(id, r.ID); e != nil {
		t.Fatal(e)
	}
	recovered.Wait()
	if task.Rows[0].State != "waiting" || f.reboots != 0 || f.launches != 1 {
		t.Fatal("late response relaunched installation")
	}
}

func (f *simulated) callWithProgress(ctx context.Context, d *device.Device, mode string, row Row, p Package, password string, onProgress func(int, string)) (response, error) {
	if mode == "prepare" && onProgress != nil {
		onProgress(31, "正在校验上传包 SHA-256")
		onProgress(33, "正在解压固件包")
		onProgress(36, "正在验证组件与安装密码 (1/1): anisotouch-config.zip")
	}
	return f.call(ctx, d, mode, row, p, password)
}

func TestPrepareProgressStreaming(t *testing.T) {
	m, _, in := setup(t, 1)
	id := start(t, m, in)
	m.Wait()
	logs := strings.Join(m.Tasks(id)[0].Rows[0].Logs, "\n")
	for _, want := range []string{"正在校验上传包 SHA-256", "正在解压固件包", "正在验证组件与安装密码"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing progress log %q in:\n%s", want, logs)
		}
	}
	raw := []byte("{\"progress\":31,\"message\":\"step1\"}\n{\"validated\":true}\n")
	var rep response
	if err := json.Unmarshal(lastNonEmptyLine(raw), &rep); err != nil || !rep.Validated {
		t.Fatalf("unexpected lastNonEmptyLine result: %+v err=%v", rep, err)
	}
}

type noSerialRemote struct {
	*simulated
}

func (n *noSerialRemote) call(ctx context.Context, d *device.Device, mode string, row Row, p Package, password string) (response, error) {
	rep, err := n.simulated.call(ctx, d, mode, row, p, password)
	if mode == "check" {
		rep.Serial = ""
	}
	return rep, err
}

func (n *noSerialRemote) callWithProgress(ctx context.Context, d *device.Device, mode string, row Row, p Package, password string, onProgress func(int, string)) (response, error) {
	return n.call(ctx, d, mode, row, p, password)
}

func TestMultipleDevicesWithoutSerial(t *testing.T) {
	m, f, in := setup(t, 2)
	m.remote = &noSerialRemote{simulated: f}
	in.Reboot = false

	preview, err := m.Precheck(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range preview.Rows {
		if r.State != "ready" {
			t.Fatalf("expected ready for device %s without serial, got %s (%s)", r.ID, r.State, r.Message)
		}
	}
	task, err := m.Start(preview.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	for _, r := range m.Tasks(task.ID)[0].Rows {
		if r.State != "waiting" {
			t.Fatalf("expected waiting for device %s, got %s (%s)", r.ID, r.State, r.Message)
		}
	}

	// Starting another task for a third device without serial while the first two are waiting must succeed.
	if err := m.db.CreateDevice(context.Background(), &device.Device{ID: "2", Name: "2", Host: "sim-2"}); err != nil {
		t.Fatal(err)
	}
	in.Devices = []string{"2"}
	start(t, m, in)
	m.Wait()
}
