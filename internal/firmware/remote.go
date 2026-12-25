package firmware

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"printer-console/internal/device"
	"printer-console/internal/ssh"
)

//go:embed device.py
var helper string

type Info struct {
	Current  string  `json:"current"`
	Model    string  `json:"model"`
	HW       float64 `json:"hw"`
	Serial   string  `json:"serial"`
	Boot     string  `json:"boot"`
	Identity string  `json:"identity"`
	Free     int64   `json:"free"`
}

type response struct {
	Info
	Error     string `json:"error"`
	Events    []int  `json:"events"`
	Failed    bool   `json:"failed"`
	Ready     bool   `json:"ready"`
	Release   string `json:"release"`
	Validated bool   `json:"validated"`
	Started   bool   `json:"started"`
}

type transport interface {
	call(context.Context, *device.Device, string, Row, Package, string) (response, error)
	upload(context.Context, *device.Device, string, string, int64, func(int, float64)) error
}

type progressTransport interface {
	callWithProgress(context.Context, *device.Device, string, Row, Package, string, func(int, string)) (response, error)
}

type remote struct{ ssh *ssh.Manager }

var command = "python3 -c '" + strings.ReplaceAll(helper, "'", "'\\''") + "'"

func (r remote) call(ctx context.Context, d *device.Device, mode string, row Row, p Package, secret string) (response, error) {
	return r.callWithProgress(ctx, d, mode, row, p, secret, nil)
}

func (r remote) callWithProgress(ctx context.Context, d *device.Device, mode string, row Row, p Package, secret string, onProgress func(int, string)) (response, error) {
	port := d.MoonrakerPort
	if port == 0 {
		port = 7125
	}
	config := "klipper_fs3"
	if model(row.Model) == "FS3 PRO" {
		config += "_pro"
	}
	data, _ := json.Marshal(map[string]any{"mode": mode, "port": port, "id": row.Job, "expected": row.Info, "components": components, "config": config, "sha": p.SHA, "target": p.Version, "password": secret})
	b, err := r.ssh.RunWithInputStream(ctx, d, command, bytes.NewReader(data), func(line string) {
		if onProgress == nil {
			return
		}
		var ev struct {
			Progress int    `json:"progress"`
			Message  string `json:"message"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Progress > 0 && ev.Message != "" {
			onProgress(ev.Progress, ev.Message)
		}
	})
	var reply response
	if err != nil {
		return reply, fmt.Errorf("SSH %s 失败，检查连接、指纹与权限 (%w)", mode, err)
	}
	if json.Unmarshal(lastNonEmptyLine(b), &reply) != nil {
		return reply, errors.New("设备响应无效")
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	return reply, nil
}

func lastNonEmptyLine(b []byte) []byte {
	lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := bytes.TrimSpace(lines[i])
		if len(trimmed) > 0 {
			return trimmed
		}
	}
	return nil
}

type uploadReader struct {
	io.Reader
	sent, size  int64
	start, last time.Time
	progress    func(int, float64)
}

func (u *uploadReader) Read(buf []byte) (int, error) {
	n, e := u.Reader.Read(buf)
	u.sent += int64(n)
	if n > 0 && (time.Since(u.last) > 500*time.Millisecond || u.sent == u.size) {
		u.progress(int(u.sent*30/u.size), float64(u.sent)/time.Since(u.start).Seconds()/(1<<20))
		u.last = time.Now()
	}
	return n, e
}

func (r remote) upload(ctx context.Context, d *device.Device, id, filename string, size int64, progress func(int, float64)) error {
	if _, err := uuid.Parse(id); err != nil {
		return err
	}
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	dir := ".pc-ota-" + id
	cmd := "umask 077 && cd \"$HOME\" && mkdir " + dir + " && cat > " + dir + "/upload.part"
	_, err = r.ssh.RunWithInput(ctx, d, cmd, &uploadReader{Reader: f, size: size, start: time.Now(), progress: progress})
	return err
}
