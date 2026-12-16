package security

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

var (
	reSSHUser     = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	reHostname    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)
	reX11Display  = regexp.MustCompile(`^:[0-9]{1,3}(\.[0-9]{1,2})?$`)
	reShellUnsafe = regexp.MustCompile(`[\s;&|$` + "`" + `<>\\'"(){}\[\]*?!~\r\n\x00]`)
)

// ValidateHost validates an IPv4/IPv6 address or RFC-1123 hostname.
func ValidateHost(host string) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return fmt.Errorf("host is required")
	}
	if strings.HasPrefix(host, "-") || reShellUnsafe.MatchString(host) {
		return fmt.Errorf("host contains invalid characters")
	}
	if ip := net.ParseIP(host); ip != nil {
		return nil
	}
	if !reHostname.MatchString(host) {
		return fmt.Errorf("invalid hostname format")
	}
	return nil
}

// ValidatePort validates a TCP port in [1, 65535].
func ValidatePort(port int, name string) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%s port %d out of range [1, 65535]", name, port)
	}
	return nil
}

// ValidateSSHUser validates a POSIX username to prevent SSH/shell injection.
func ValidateSSHUser(user string) error {
	if !reSSHUser.MatchString(user) || strings.HasPrefix(user, "-") {
		return fmt.Errorf("invalid ssh_user %q", user)
	}
	return nil
}

// ValidateX11Display validates an X11 display string such as ":0" or ":0.0".
func ValidateX11Display(display string) error {
	if !reX11Display.MatchString(display) {
		return fmt.Errorf("invalid x11_display %q (expected e.g. :0)", display)
	}
	return nil
}

// ValidateXauthorityPath validates an absolute remote Xauthority file path.
func ValidateXauthorityPath(p string) error {
	if p == "" || !strings.HasPrefix(p, "/") {
		return fmt.Errorf("xauthority_path must be an absolute path")
	}
	if reShellUnsafe.MatchString(p) || strings.Contains(p, "..") {
		return fmt.Errorf("xauthority_path contains unsafe characters")
	}
	return nil
}

// ShellQuote wraps an argument in POSIX single quotes, escaping single quotes safely.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RedactText replaces non-empty secret text with its byte length so audit logs
// never leak typed passwords or credentials.
func RedactText(s string) string {
	if s == "" {
		return "<empty>"
	}
	return fmt.Sprintf("<redacted len=%d>", len([]rune(s)))
}
