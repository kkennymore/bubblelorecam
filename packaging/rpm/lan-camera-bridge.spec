Name:           lan-camera-bridge
Version:        1.0.0
Release:        1%{?dist}
Summary:        Wireless Android camera bridge for OBS over your LAN (WebRTC)

License:        MIT
URL:            https://github.com/lan-camera-bridge
Source0:        lan-camera-bridge-linux-amd64
Source1:        lan-camera-bridge.service
Source2:        LICENSE

# The Go binary is statically linked (CGO disabled), so there are no shared
# library dependencies. WebRTC needs IPv4 multicast on the LAN plus the LAN
# HTTPS port (8765) open in firewalld for phones to connect.
Requires:       systemd
BuildArch:      x86_64

%description
BubbleloreCam turns Android phones into wireless camera sources for OBS
using only a browser (Chrome) on the phone and WebRTC over your local
network - no Android app needed. Multiple phones are supported, each with
its own camera number and OBS Browser Source, and any device on the LAN can
also watch a live viewer page.

%prep

%build

%install
install -D -m 0755 %{SOURCE0} %{buildroot}%{_bindir}/lan-camera-bridge
install -D -m 0644 %{SOURCE1} %{buildroot}/usr/lib/systemd/system/lan-camera-bridge.service
install -D -m 0644 %{SOURCE2} %{buildroot}/usr/share/licenses/lan-camera-bridge/LICENSE
mkdir -p %{buildroot}/var/lib/lan-camera-bridge

%check

%files
%{_bindir}/lan-camera-bridge
/usr/lib/systemd/system/lan-camera-bridge.service
%license /usr/share/licenses/lan-camera-bridge/LICENSE
%dir %attr(0750, lan-camera-bridge, lan-camera-bridge) /var/lib/lan-camera-bridge

%pre
# Create a dedicated unprivileged service user for the bridge.
getent passwd lan-camera-bridge >/dev/null 2>&1 || \
    useradd -r -d /var/lib/lan-camera-bridge -M -s /usr/sbin/nologin lan-camera-bridge
exit 0

%post
systemctl daemon-reload >/dev/null 2>&1 || true
chown -R lan-camera-bridge:lan-camera-bridge /var/lib/lan-camera-bridge 2>/dev/null || true
systemctl enable lan-camera-bridge >/dev/null 2>&1 || true
systemctl restart lan-camera-bridge >/dev/null 2>&1 || true
echo "BubbleloreCam installed. Admin page: http://127.0.0.1:8766/"
echo "If phones cannot connect, allow TCP 8765 through firewalld:"
echo "  sudo firewall-cmd --permanent --add-port=8765/tcp && sudo firewall-cmd --reload"

%preun
if [ $1 -eq 0 ]; then
    systemctl stop lan-camera-bridge >/dev/null 2>&1 || true
    systemctl disable lan-camera-bridge >/dev/null 2>&1 || true
fi
exit 0

%postun
systemctl daemon-reload >/dev/null 2>&1 || true
exit 0

%changelog
* Mon Aug 17 2026 BubbleloreCam <maintainers@lan-camera-bridge.invalid> - 1.0.0-1
- Initial RPM packaging: static binary, systemd service, dedicated service user.