package api

import (
	"errors"
	"net"
	"net/http"

	"printer-console/internal/firmware"
)

func (s *Server) registerFirmware(mux *http.ServeMux) {
	for _, pattern := range []string{
		"POST /api/v1/firmware/packages",
		"POST /api/v1/firmware/precheck",
		"POST /api/v1/firmware/tasks",
		"GET /api/v1/firmware/tasks",
		"GET /api/v1/firmware/tasks/{id}",
		"POST /api/v1/firmware/tasks/{id}/cancel",
		"POST /api/v1/firmware/tasks/{id}/recheck",
		"GET /api/v1/settings/firmware-credential",
		"PUT /api/v1/settings/firmware-credential",
		"DELETE /api/v1/settings/firmware-credential",
	} {
		mux.HandleFunc(pattern, s.handleFirmware)
	}
}

func (s *Server) handleFirmware(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !net.ParseIP(host).IsLoopback() || r.Header.Get("X-PrinterConsole-Firmware") != "1" {
		s.writeError(w, r, 403, "forbidden", "请在运行 PrinterConsole 的电脑上操作", nil)
		return
	}
	m := s.svc.Firmware
	var out any = map[string]bool{"ok": true}
	var err error
	switch r.Pattern {
	case "POST /api/v1/firmware/packages":
		out, err = m.Upload(r.URL.Query().Get("name"), r.Body)
	case "POST /api/v1/firmware/precheck":
		in := firmware.Request{Options: firmware.Defaults()}
		if err = decodeJSON(r, &in); err == nil {
			out, err = m.Precheck(r.Context(), in)
		}
	case "POST /api/v1/firmware/tasks":
		var in struct {
			Preview string `json:"preview_id"`
		}
		if err = decodeJSON(r, &in); err == nil {
			out, err = m.Start(in.Preview)
		}
	case "GET /api/v1/firmware/tasks":
		out = m.Tasks("")
	case "GET /api/v1/firmware/tasks/{id}":
		list := m.Tasks(r.PathValue("id"))
		if len(list) == 0 {
			err = errors.New("任务不存在")
		} else {
			out = list[0]
		}
	case "POST /api/v1/firmware/tasks/{id}/cancel":
		err = m.Cancel(r.PathValue("id"), r.URL.Query().Get("device_id"))
	case "POST /api/v1/firmware/tasks/{id}/recheck":
		err = m.Recheck(r.PathValue("id"), r.URL.Query().Get("device_id"))
	default:
		if r.Method == http.MethodPut {
			var in struct {
				Password string `json:"password"`
			}
			if decodeJSON(r, &in) != nil {
				err = errors.New("密码格式错误")
			} else {
				err = m.Credential(in.Password, false)
			}
		} else if r.Method == http.MethodDelete {
			err = m.Credential("", true)
		}
		saved, pending := m.HasPassword()
		out = map[string]bool{"saved": saved, "pending": pending}
	}
	if err != nil {
		s.writeError(w, r, 400, "firmware_error", err.Error(), nil)
		return
	}
	s.writeJSON(w, 200, out)
}
