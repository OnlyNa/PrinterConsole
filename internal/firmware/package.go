package firmware

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Package struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Build    string   `json:"build"`
	SHA      string   `json:"sha256"`
	Size     int64    `json:"size"`
	Expanded int64    `json:"expanded"`
	MinHW    float64  `json:"min_hw"`
	Models   []string `json:"models"`
}

type release struct {
	Version string  `json:"version"`
	Project string  `json:"project_name"`
	Model   string  `json:"model"`
	Min     float64 `json:"min_hw_version"`
}

var packageName = regexp.MustCompile(`^fibreseek-sk3-([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+)(?:\.([0-9]+))?\.fibrepack$`)
var components = []string{"anisotouch-config.zip", "klipper.zip", "moonraker.zip", "crowsnest.zip", "fibretouch-ai.zip", "fibretouch-remote.zip"}

const maxSize = 2 << 30

func versionParts(v string) ([4]int, error) {
	var out [4]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 4 {
		return out, errors.New("无法识别四段固件版本")
	}
	for i, p := range parts {
		x, e := strconv.ParseUint(p, 10, 31)
		if e != nil {
			return out, errors.New("版本号格式错误")
		}
		out[i] = int(x)
	}
	return out, nil
}

func operation(current, target string) (string, error) {
	a, e := versionParts(current)
	if e != nil {
		return "", e
	}
	b, e := versionParts(target)
	if e != nil {
		return "", e
	}
	for i := range a {
		if a[i] < b[i] {
			return "升级", nil
		}
		if a[i] > b[i] {
			return "降级", nil
		}
	}
	return "重刷", nil
}

func entries(files []*zip.File) (map[string]*zip.File, int64, error) {
	out := map[string]*zip.File{}
	var total int64
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) || path.Clean(name) != name || strings.ContainsAny(name, "\\:\x00") || (!f.Mode().IsRegular() && !f.Mode().IsDir()) || out[name] != nil {
			return nil, 0, errors.New("压缩包存在异常路径、链接或重复条目")
		}
		if path.Base(name) == "fibretouch-factory.zero" {
			return nil, 0, errors.New("暂不支持工厂固件")
		}
		if f.UncompressedSize64 > uint64(8<<30-total) {
			return nil, 0, errors.New("解压内容过大")
		}
		total += int64(f.UncompressedSize64)
		out[name] = f
	}
	return out, total, nil
}

func readEntry(f *zip.File, limit uint64) ([]byte, error) {
	if f == nil || f.UncompressedSize64 == 0 || f.UncompressedSize64 > limit {
		return nil, errors.New("固件文件缺失或过大")
	}
	r, e := f.Open()
	if e != nil {
		return nil, e
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, int64(limit)+1))
}

func inspect(filename string, p *Package) error {
	m := packageName.FindStringSubmatch(p.Name)
	if m == nil {
		return errors.New("请选择原始 fibreseek-sk3-版本号.fibrepack 文件")
	}
	z, e := zip.OpenReader(filename)
	if e != nil {
		return errors.New("无法打开固件压缩包")
	}
	defer z.Close()
	files, n, e := entries(z.File)
	if e != nil {
		return e
	}
	p.Expanded = n
	for _, name := range append([]string{"anisotouch", "fibreseek-installer"}, components...) {
		if f := files[name]; f == nil || f.UncompressedSize64 == 0 || f.FileInfo().IsDir() {
			return fmt.Errorf("固件缺少 %s", name)
		}
	}
	for _, name := range []string{"release_info_en.json", "release_info_cn.json"} {
		buf, e := readEntry(files[name], 1<<20)
		var r release
		if e != nil || json.Unmarshal(buf, &r) != nil || r.Project != "fibretouch-fs3" || r.Min <= 0 || strings.TrimPrefix(r.Version, "v") != m[1] || (p.MinHW > 0 && p.MinHW != r.Min) {
			return fmt.Errorf("%s 版本、项目或硬件信息不一致", name)
		}
		model := strings.ToLower(strings.Join(strings.Fields(r.Model), ""))
		if model != "fibreseek3" && model != "fibreseeker3" && model != "fibreseeker3pro" && model != "fibreseek3pro" {
			return errors.New("不支持的固件机型")
		}
		p.Version = m[1]
		p.Build = m[2]
		p.MinHW = r.Min
	}
	if _, e = versionParts(p.Version); e != nil {
		return e
	}
	data, e := readEntry(files["anisotouch-config.zip"], 64<<20)
	if e != nil {
		return e
	}
	cfg, e := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if e != nil {
		return errors.New("机型配置压缩包损坏")
	}
	conf, _, e := entries(cfg.File)
	if e != nil {
		return e
	}
	for _, model := range []string{"FS3", "FS3 PRO"} {
		dir := "klipper_fs3"
		if model == "FS3 PRO" {
			dir += "_pro"
		}
		if f := conf[dir+"/printer.cfg"]; f != nil && f.UncompressedSize64 > 0 {
			p.Models = append(p.Models, model)
		}
	}
	if len(p.Models) == 0 {
		return errors.New("未找到支持的机型配置")
	}
	return nil
}

func (m *Manager) file(id string) string { return filepath.Join(m.dir, id+".fibrepack") }

// Retain recent bundles for failed-device retries. Only the console's UUID
// files in its own cache are eligible, never the operator's original file.
func (m *Manager) pruneCache() {
	files, _ := os.ReadDir(m.dir)
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".fibrepack")
		if !ok || len(id) != 36 || f.IsDir() {
			continue
		}
		if _, e := uuid.Parse(id); e != nil {
			continue
		}
		if info, e := f.Info(); e == nil && time.Since(info.ModTime()) > 7*24*time.Hour {
			if os.Remove(m.file(id)) == nil {
				delete(m.packages, id)
			}
		}
	}
}

func (m *Manager) Upload(name string, r io.Reader) (Package, error) {
	p := Package{ID: uuid.NewString(), Name: name}
	if !packageName.MatchString(name) {
		return p, errors.New("请选择原始 fibreseek-sk3-版本号.fibrepack 文件")
	}
	if e := os.MkdirAll(m.dir, 0700); e != nil {
		return p, e
	}
	dest := m.file(p.ID)
	f, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return p, e
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(dest)
		}
	}()
	h := sha256.New()
	p.Size, e = io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxSize+1))
	closeErr := f.Close()
	if e != nil || closeErr != nil || p.Size > maxSize {
		return p, errors.New("保存固件失败或文件超过 2 GiB")
	}
	p.SHA = hex.EncodeToString(h.Sum(nil))
	if e = inspect(dest, &p); e != nil {
		return p, e
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Share identical packages across batches, including retries after restart.
	for _, old := range m.packages {
		if old.SHA == p.SHA && old.Name == p.Name {
			if fi, e := os.Stat(m.file(old.ID)); e == nil && fi.Size() == p.Size {
				now := time.Now()
				_ = os.Chtimes(m.file(old.ID), now, now)
				return old, nil
			}
		}
	}
	m.packages[p.ID] = p
	ok = true
	return p, nil
}
