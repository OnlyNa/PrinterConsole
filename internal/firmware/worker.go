package firmware

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/monitor"
	"printer-console/internal/storage"
)

// A worker owns a private row. Only publish copies under the manager lock.
type worker struct {
	*Manager
	ctx context.Context
	t   *Task
	i   int
	row Row
	d   *device.Device
}

func (m *Manager) spawn(t *Task, i int, slots chan struct{}, secret string, recovering bool) {
	ctx, cancel := context.WithCancel(m.ctx)
	w := &worker{Manager: m, ctx: ctx, t: t, i: i, row: t.Rows[i]}
	m.active[w.row.ID] = &execution{cancel}
	m.syncBusyLocked(w.row.ID)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer func() {
			m.mu.Lock()
			delete(m.active, w.row.ID)
			m.syncBusyLocked(w.row.ID)
			m.mu.Unlock()
		}()
		if slots != nil {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				w.abort(ctx.Err())
				return
			}
		}
		d, err := m.db.GetDevice(ctx, w.row.ID)
		if err != nil || (!recovering && d.Host != w.row.Host) {
			if recovering {
				w.publish("unknown", "无法确认设备地址，请核实后复查", w.row.Progress)
			} else {
				w.abort(errors.New("设备地址发生变化"))
			}
			return
		}
		w.d = d
		if recovering {
			w.watch(true)
			return
		}
		w.revoke(d.ID)
		w.execute(secret)
	}()
}

func (w *worker) publish(state, message string, progress int) bool {
	m := w.Manager
	m.mu.Lock()
	r := &w.row
	if state == "install" && r.State == "verify" && w.ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	changed := state != r.State || message != r.Message
	if !changed && progress == r.Progress && state != "upload" {
		m.mu.Unlock()
		return true
	}
	if changed {
		r.Logs = append(r.Logs, time.Now().Format("15:04:05")+"  "+message)
	}
	r.State = state
	r.Message = message
	r.Progress = progress
	if state != "upload" {
		r.Speed = 0
	}
	if changed {
		if err := m.save(w.t.ID, nil, r); err != nil {
			r.State = "unknown"
			r.Message = "无法保存升级记录，请检查本地存储"
			m.initErr = err
		}
	}
	w.t.Rows[w.i] = *r
	m.syncBusyLocked(r.ID)
	rowCopy := *r
	rowCopy.Logs = slices.Clone(r.Logs)
	ok := r.State == state
	m.mu.Unlock()

	m.hub.Broadcast(monitor.Event{Type: "firmware.progress", DeviceID: rowCopy.ID, Payload: map[string]any{"task_id": w.t.ID, "row": &rowCopy}})
	if changed && state != "upload" {
		result := "ok"
		if rowCopy.State == "unknown" || rowCopy.State == "failed" {
			result = "error"
		}
		m.audit.Record(context.Background(), storage.AuditRecord{ActorType: "system", DeviceID: rowCopy.ID, Action: "firmware." + rowCopy.State, ParamsSummary: w.t.ID + " " + rowCopy.Message, Result: result})
	}
	return ok
}

func (w *worker) abort(err error) {
	if w.Manager.ctx.Err() != nil {
		return
	}
	if w.ctx.Err() != nil {
		w.publish("cancelled", "已取消，未启动安装", 0)
		return
	}
	w.publish("failed", err.Error(), w.row.Progress)
}

func (w *worker) call(mode string, timeout time.Duration, secret string) (response, error) {
	return w.callWithProgress(mode, timeout, secret, nil)
}

func (w *worker) callWithProgress(mode string, timeout time.Duration, secret string, onProgress func(int, string)) (response, error) {
	ctx, cancel := context.WithTimeout(w.ctx, timeout)
	defer cancel()
	if pt, ok := w.remote.(progressTransport); ok {
		return pt.callWithProgress(ctx, w.d, mode, w.row, w.t.Package, secret, onProgress)
	}
	return w.remote.call(ctx, w.d, mode, w.row, w.t.Package, secret)
}

func (w *worker) clean() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = w.remote.call(ctx, w.d, "clean", w.row, w.t.Package, "")
}

func (w *worker) execute(secret string) {
	p := w.t.Package
	next := w.row
	if e := w.probe(w.ctx, w.d, &next, p, w.t.Options); e != nil {
		w.abort(e)
		return
	}
	if next.Serial != w.row.Serial || next.Identity != w.row.Identity || next.Current != w.row.Current || next.Model != w.row.Model || next.HW != w.row.HW || next.Boot != w.row.Boot {
		w.abort(errors.New("设备状态或身份已变化，请重新预检"))
		return
	}
	if w.ctx.Err() != nil {
		w.abort(w.ctx.Err())
		return
	}
	if !w.publish("upload", "正在上传", 0) {
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Minute)
	err := w.remote.upload(ctx, w.d, w.row.Job, w.file(p.ID), p.Size, func(percent int, speed float64) {
		if ctx.Err() == nil {
			w.row.Speed = speed
			w.publish("upload", "正在上传", percent)
		}
	})
	cancel()
	if err != nil {
		w.clean()
		w.abort(fmt.Errorf("上传失败：%w", err))
		return
	}
	if w.ctx.Err() != nil {
		w.clean()
		w.abort(w.ctx.Err())
		return
	}
	if !w.publish("verify", "校验固件、解压并验证安装密码", 30) {
		w.clean()
		return
	}
	res, e := w.callWithProgress("prepare", 20*time.Minute, secret, func(pct int, msg string) {
		if w.ctx.Err() == nil && pct > 0 && msg != "" {
			w.publish("verify", msg, pct)
		}
	})
	if e != nil || !res.Validated {
		if e == nil {
			e = errors.New("未收到组件验证结果")
		}
		w.clean()
		w.abort(e)
		return
	}
	if w.ctx.Err() != nil {
		w.clean()
		w.abort(w.ctx.Err())
		return
	}
	if e = w.validated(secret); e != nil {
		w.clean()
		w.abort(e)
		return
	}
	w.row.Started = time.Now()
	if !w.publish("install", "复核设备并启动安装器", 40) {
		w.clean()
		w.abort(context.Canceled)
		return
	}
	res, e = w.call("launch", 90*time.Second, secret)
	if e != nil && res.Error != "" {
		w.clean()
		w.abort(e)
		return
	}
	if e != nil || !res.Started {
		w.publish("install", "启动回执未确认，正在核对日志", 40)
	}
	w.watch(false)
}

func phase(rep response) (int, string) {
	labels := []string{"安装器已启动", "更新软件组件", "配置设备", "更新上位机", "更新主板和工具头", "安装收尾中"}
	pct := []int{42, 50, 65, 75, 90, 94}
	if rep.Failed || slices.Contains(rep.Events, 6) {
		return -1, "安装器报告失败，请查看设备安装日志"
	}
	if len(rep.Events) == 0 || rep.Events[0] != 0 {
		return 0, ""
	}
	if slices.Contains(rep.Events[1:], 0) {
		return -2, "出现多次安装记录，需人工核实"
	}
	last := rep.Events[len(rep.Events)-1]
	if last == 7 {
		if len(rep.Events) >= 3 && rep.Events[len(rep.Events)-2] == 5 {
			return 95, "安装完成"
		}
		return -2, "安装结果不完整"
	}
	if last < 0 || last >= len(labels) {
		return -2, "无法识别安装状态"
	}
	return pct[last], labels[last]
}

func sameVersion(a, b string) bool { return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v") }

func (w *worker) watch(recheck bool) {
	r := &w.row
	deadline := r.Started.Add(20 * time.Minute)
	if !r.RebootAt.IsZero() {
		deadline = r.RebootAt.Add(5 * time.Minute)
	}
	if recheck && time.Now().After(deadline) {
		deadline = time.Now().Add(30 * time.Second)
	}
	for w.ctx.Err() == nil {
		rep, err := w.call("status", 15*time.Second, "")
		if w.ctx.Err() != nil {
			return
		}
		if err == nil {
			if rep.Boot != "" && rep.Boot != r.Boot {
				if r.Progress < 95 {
					w.publish("failed", "设备提前重启，无法确认本次安装成功", r.Progress)
					return
				}
				if rep.Ready && sameVersion(rep.Current, w.t.Package.Version) {
					if w.publish("done", "重启及版本验证通过", 100) {
						w.clean()
					}
					return
				}
			} else if r.RebootAt.IsZero() {
				progress, label := phase(rep)
				switch {
				case progress == -1:
					w.publish("failed", label, r.Progress)
					return
				case progress == -2:
					w.publish("unknown", label, r.Progress)
					return
				case progress == 95:
					if !sameVersion(rep.Release, w.t.Package.Version) {
						w.publish("unknown", "安装后发布版本不匹配", 94)
						return
					}
					if !w.t.Reboot || time.Since(r.Started) > 20*time.Minute {
						w.publish("waiting", "已安装，等待手动重启后复核", 95)
						return
					}
					r.RebootAt = time.Now()
					deadline = r.RebootAt.Add(5 * time.Minute)
					if !w.publish("reboot", "安装完成，等待重启及版本验证", 95) {
						return
					}
					if resp, e := w.call("reboot", 20*time.Second, ""); e != nil && resp.Error != "" {
						w.publish("waiting", "重启未确认，请手动重启后复核", 95)
						return
					}
				case progress > r.Progress:
					if !w.publish("install", label, progress) {
						return
					}
				}
			}
		}
		if time.Now().After(deadline) {
			reason := "监控超时，设备可能仍在安装，请复核"
			if !r.RebootAt.IsZero() {
				reason = "重启或版本验证超时，请复核"
			}
			if err != nil {
				reason += " · " + err.Error()
			}
			w.publish("unknown", reason, r.Progress)
			return
		}
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(w.poll):
		}
	}
}
