package discovery

import (
	"net"
	"strings"
)

// NetworkInterfaceInfo describes a local network interface and its mDNS suitability.
type NetworkInterfaceInfo struct {
	Name        string   `json:"name"`
	Index       int      `json:"index"`
	MAC         string   `json:"mac,omitempty"`
	IPv4s       []string `json:"ipv4s"`
	IPv6s       []string `json:"ipv6s"`
	Up          bool     `json:"up"`
	Multicast   bool     `json:"multicast"`
	Loopback    bool     `json:"loopback"`
	Kind        string   `json:"kind"` // ethernet | wifi | wsl | hyperv | docker | vpn | tun | loopback | other
	Virtual     bool     `json:"virtual"`
	Recommended bool     `json:"recommended"`
	Selected    bool     `json:"selected"`
}

func classifyInterface(iface net.Interface) (kind string, virtual bool) {
	if iface.Flags&net.FlagLoopback != 0 {
		return "loopback", true
	}
	lower := strings.ToLower(iface.Name)
	switch {
	case strings.Contains(lower, "wsl") || strings.Contains(lower, "vethernet (wsl"):
		return "wsl", true
	case strings.Contains(lower, "hyper-v") || strings.Contains(lower, "vethernet"):
		return "hyperv", true
	case strings.HasPrefix(lower, "docker") || strings.HasPrefix(lower, "br-") || strings.HasPrefix(lower, "veth"):
		return "docker", true
	case strings.Contains(lower, "wireguard") || strings.HasPrefix(lower, "wg") ||
		strings.Contains(lower, "tailscale") || strings.Contains(lower, "zerotier") ||
		strings.Contains(lower, "openvpn") || strings.Contains(lower, "vpn") ||
		strings.Contains(lower, "cisco") || strings.Contains(lower, "clash") ||
		strings.Contains(lower, "sing-box") || strings.Contains(lower, "wintun"):
		return "vpn", true
	case strings.HasPrefix(lower, "tun") || strings.HasPrefix(lower, "tap") || strings.HasPrefix(lower, "utun"):
		return "tun", true
	case strings.Contains(lower, "wi-fi") || strings.Contains(lower, "wifi") ||
		strings.Contains(lower, "wlan") || strings.HasPrefix(lower, "wlp") ||
		strings.Contains(lower, "wireless") || strings.Contains(lower, "无线"):
		return "wifi", false
	case strings.Contains(lower, "ethernet") || strings.HasPrefix(lower, "eth") ||
		strings.HasPrefix(lower, "enp") || strings.HasPrefix(lower, "eno") ||
		strings.HasPrefix(lower, "ens") || strings.Contains(lower, "以太网"):
		return "ethernet", false
	case strings.Contains(lower, "vmware") || strings.Contains(lower, "virtualbox") || strings.Contains(lower, "vbox"):
		return "other", true
	default:
		if iface.Flags&net.FlagPointToPoint != 0 {
			return "tun", true
		}
		return "other", false
	}
}

// InspectInterfaces enumerates local interfaces, classifies virtual/physical NICs,
// and returns the interfaces selected for mDNS discovery.
func InspectInterfaces(selectedNames []string) ([]NetworkInterfaceInfo, []net.Interface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}

	manualSet := make(map[string]bool, len(selectedNames))
	for _, n := range selectedNames {
		if t := strings.TrimSpace(n); t != "" {
			manualSet[t] = true
		}
	}

	var infos []NetworkInterfaceInfo
	var rawRecommended []net.Interface
	var rawFallback []net.Interface
	var rawManual []net.Interface

	for _, ifi := range ifaces {
		kind, virtual := classifyInterface(ifi)
		info := NetworkInterfaceInfo{
			Name:      ifi.Name,
			Index:     ifi.Index,
			MAC:       ifi.HardwareAddr.String(),
			IPv4s:     []string{},
			IPv6s:     []string{},
			Up:        ifi.Flags&net.FlagUp != 0,
			Multicast: ifi.Flags&net.FlagMulticast != 0,
			Loopback:  ifi.Flags&net.FlagLoopback != 0,
			Kind:      kind,
			Virtual:   virtual,
		}
		addrs, err := ifi.Addrs()
		if err == nil {
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				if v4 := ipNet.IP.To4(); v4 != nil {
					if !v4.IsLinkLocalUnicast() {
						info.IPv4s = append(info.IPv4s, v4.String())
					}
				} else if ipNet.IP.To16() != nil && !ipNet.IP.IsLoopback() {
					info.IPv6s = append(info.IPv6s, ipNet.IP.String())
				}
			}
		}

		info.Recommended = info.Up && info.Multicast && !info.Loopback && !info.Virtual && len(info.IPv4s) > 0
		if len(manualSet) > 0 {
			if manualSet[ifi.Name] && info.Up && !info.Loopback {
				info.Selected = true
				rawManual = append(rawManual, ifi)
			}
		} else {
			if info.Recommended {
				info.Selected = true
				rawRecommended = append(rawRecommended, ifi)
			} else if info.Up && info.Multicast && !info.Loopback && len(info.IPv4s) > 0 {
				rawFallback = append(rawFallback, ifi)
			}
		}
		infos = append(infos, info)
	}

	if len(manualSet) > 0 {
		return infos, rawManual, nil
	}
	if len(rawRecommended) > 0 {
		return infos, rawRecommended, nil
	}
	// Fallback if all non-loopback NICs were classified virtual (e.g. VM bridge).
	for i := range infos {
		if infos[i].Up && infos[i].Multicast && !infos[i].Loopback && len(infos[i].IPv4s) > 0 {
			infos[i].Selected = true
		}
	}
	return infos, rawFallback, nil
}

// InterfaceSnapshotKey produces a deterministic signature of active IP/interface
// state so interface changes (Wi-Fi switch, VPN toggle, cable plug) can be detected.
func InterfaceSnapshotKey(infos []NetworkInterfaceInfo) string {
	var b strings.Builder
	for _, info := range infos {
		if !info.Up || info.Loopback {
			continue
		}
		b.WriteString(info.Name)
		b.WriteByte('=')
		b.WriteString(strings.Join(info.IPv4s, ","))
		b.WriteByte(';')
	}
	return b.String()
}
