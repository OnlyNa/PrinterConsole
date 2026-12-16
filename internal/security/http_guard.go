package security

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// IsLoopbackHost checks whether a Host header targets localhost/127.0.0.1/[::1]
// to mitigate DNS rebinding attacks.
func IsLoopbackHost(hostHeader string) bool {
	if hostHeader == "" {
		return false
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsAllowedOrigin validates that an Origin header matches the request Host
// or is empty (non-browser native clients such as curl/MCP clients).
func IsAllowedOrigin(r *http.Request, allowLAN bool) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if !allowLAN && !IsLoopbackHost(u.Host) {
		return false
	}
	// Enforce same-origin host (or Vite dev server localhost:5173 during local dev).
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if IsLoopbackHost(u.Host) && IsLoopbackHost(r.Host) {
		// Allow local Vite dev server on loopback during development.
		_, port, _ := net.SplitHostPort(u.Host)
		if port == "5173" {
			return true
		}
	}
	return false
}

// LocalHTTPGuard protects HTTP and WebSocket endpoints against DNS rebinding
// and cross-site request/WebSocket hijacking.
func LocalHTTPGuard(allowLAN bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowLAN && !IsLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if !IsAllowedOrigin(r, allowLAN) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		// Reject cross-site browser mutations via Sec-Fetch-Site when present.
		if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" {
			if sfs != "same-origin" && sfs != "same-site" && sfs != "none" {
				http.Error(w, "cross-site request blocked", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// BearerTokenMatches compares two bearer tokens in constant time.
func BearerTokenMatches(provided, expected string) bool {
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// ExtractBearerToken extracts a Bearer token from the Authorization header.
func ExtractBearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}
