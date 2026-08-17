package network

import (
	"net"
	"testing"
)

func TestIsVirtual(t *testing.T) {
	cases := map[string]bool{
		"Ethernet":                      false,
		"Wi-Fi":                         false,
		"Local Area Connection":         false,
		"Loopback":                      true,
		"vEthernet (Default Switch)":    true,
		"VirtualBox Host-Only Network":  true,
		"DockerNAT":                     true,
		"VMware Network Adapter VMnet8": true,
		"Tailscale":                     true,
		"Bluetooth Network Connection":  true,
		"Wi-Fi Direct Virtual Adapter":  true,
	}
	for name, want := range cases {
		if got := isVirtual(name); got != want {
			t.Errorf("isVirtual(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestFindAvailablePort(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	got := FindAvailablePort(port)
	if got == port {
		t.Errorf("FindAvailablePort(%d) returned occupied port %d", port, got)
	}
	if got <= port {
		t.Errorf("FindAvailablePort(%d) = %d, want a later port", port, got)
	}
}

func TestFindAvailablePortUnoccupied(t *testing.T) {
	got := FindAvailablePort(59000)
	if got != 59000 {
		t.Errorf("FindAvailablePort(59000) = %d, want 59000", got)
	}
}

func TestDetectNoError(t *testing.T) {
	ifaces, err := ListInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("detected %d interfaces", len(ifaces))
	for _, ifc := range ifaces {
		if ifc.IP.To4() == nil {
			t.Errorf("interface %s has non-IPv4 address %v", ifc.Name, ifc.IP)
		}
		t.Logf("%s -> %s", ifc.Name, ifc.IP.String())
	}
}

func TestFindInterfaceByName(t *testing.T) {
	ifaces := []InterfaceInfo{{Name: "Ethernet", IP: net.ParseIP("192.168.1.5")}}
	if _, ok := FindInterfaceByName("ethernet", ifaces); !ok {
		t.Error("case-insensitive lookup failed")
	}
	if _, ok := FindInterfaceByName("missing", ifaces); ok {
		t.Error("missing interface should not be found")
	}
}
