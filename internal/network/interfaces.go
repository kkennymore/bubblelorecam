package network

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

type InterfaceInfo struct {
	Name string `json:"name"`
	IP   net.IP `json:"ip"`
}

var virtualSubstrings = []string{
	"loopback", "virtualbox", "vethernet", "docker", "vmware",
	"vmnet", "hyper-v", "wsl", "tailscale", "zerotier", "vpn",
	"wireguard", "nordvpn", "tap-", "tun", "tunnel", "bluetooth",
	"wi-fi direct", "fake", "ndis", "awusb",
}

func isVirtual(name string) bool {
	lower := strings.ToLower(name)
	for _, v := range virtualSubstrings {
		if strings.Contains(lower, v) {
			return true
		}
	}
	return false
}

func localIPv4s(iface net.Interface) []net.IP {
	addrs, err := iface.Addrs()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil {
			continue
		}
		if ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
			continue
		}
		out = append(out, ip4)
	}
	return out
}

// ListInterfaces returns up IPv4 addresses of non-virtual interfaces.
func ListInterfaces() ([]InterfaceInfo, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []InterfaceInfo
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if isVirtual(iface.Name) {
			continue
		}
		for _, ip := range localIPv4s(iface) {
			out = append(out, InterfaceInfo{Name: iface.Name, IP: ip})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func hasDefaultRouteIP() net.IP {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return nil
	}
	defer conn.Close()
	if la, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return la.IP
	}
	return nil
}

// Detect picks the interface that owns the default-route source IP,
// falling back to the first usable interface.
func Detect() (InterfaceInfo, error) {
	ifaces, err := ListInterfaces()
	if err != nil {
		return InterfaceInfo{}, err
	}
	if len(ifaces) == 0 {
		return InterfaceInfo{}, fmt.Errorf("no suitable LAN network interface found; connect the computer to Wi-Fi or Ethernet and try again")
	}
	defIP := hasDefaultRouteIP()
	if defIP != nil {
		for _, ifc := range ifaces {
			if ifc.IP.Equal(defIP) {
				return ifc, nil
			}
		}
	}
	return ifaces[0], nil
}

func FindInterfaceByName(name string, ifaces []InterfaceInfo) (InterfaceInfo, bool) {
	for _, ifc := range ifaces {
		if strings.EqualFold(ifc.Name, name) {
			return ifc, true
		}
	}
	return InterfaceInfo{}, false
}

// FindAvailablePort returns the first free TCP port starting from preferred.
func FindAvailablePort(preferred int) int {
	for p := preferred; p < preferred+200; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err == nil {
			_ = l.Close()
			return p
		}
	}
	return preferred
}
