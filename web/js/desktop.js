const $ = (id) => document.getElementById(id);
let status = null;

function flash(btn, text) {
	const orig = btn.textContent;
	btn.textContent = text;
	setTimeout(() => { btn.textContent = orig; }, 1200);
}

function copyText(text) {
	navigator.clipboard.writeText(text).then(() => {
		const btn = document.activeElement;
		if (btn) flash(btn, "Copied!");
	}).catch(() => {
		const ta = document.createElement('textarea');
		ta.value = text;
		document.body.appendChild(ta);
		ta.select();
		document.execCommand('copy');
		document.body.removeChild(ta);
	});
}

function openModal(id) { $(id).classList.add('open'); }
function closeModal(id) { $(id).classList.remove('open'); }
window.closeModal = closeModal;

async function fetchJSON(url, opts) {
	const res = await fetch(url, opts);
	return res.json();
}

function openBrowser(target) {
	fetch('/api/open?target=' + target);
}

function cameraCard(c) {
	const st = c.stats || {};
	const connected = !!c.connected;
	const rows = [
		['Codec', st.codec || '—'],
		['Camera', st.camera || '—'],
		['Resolution', st.resolution || '—'],
		['Frame Rate', st.fps ? Math.round(st.fps) + ' FPS' : '—'],
		['Bitrate', st.bitrate_kbps ? st.bitrate_kbps.toFixed(1) + ' Mbps' : '—'],
		['Packet Loss', st.packet_loss != null ? st.packet_loss.toFixed(2) + '%' : '—'],
		['Latency', st.latency_ms != null ? Math.round(st.latency_ms) + ' ms' : '—'],
		['Packets', st.packets ? st.packets.toLocaleString() : '—'],
	];
	return `
	<div class="panel camera-card ${connected ? 'active' : ''}">
		<div class="camera-head">
			<div>
				<span class="camera-badge">CAM ${c.index}</span>
				<span class="camera-title">${connected ? 'Streaming' : 'Waiting for phone…'}</span>
			</div>
			<div style="display:flex;align-items:center;gap:8px;">
				<span class="viewers-count ${c.viewers ? 'on' : ''}" title="Live viewers">${c.viewers || 0} VIEWERS</span>
				<span class="status-dot ${connected ? 'ok' : 'warn'}"></span>
			</div>
		</div>
		<div class="urlbox">${c.phone_url}</div>
		<div class="row">
			<button class="mini" data-copy="${c.phone_url}">Copy Phone URL</button>
			<button class="mini ghost" onclick="openBrowser('phone&camera=${c.index}')">Open Phone Page</button>
			<button class="mini" data-copy="${c.view_url}">Copy View Link</button>
			<button class="mini ghost" onclick="openBrowser('obs&camera=${c.index}')">Open OBS Page</button>
			<button class="mini" data-copy="${c.obs_url}">Copy OBS URL</button>
		</div>
		${connected ? `<table class="stats-table">${rows.map(r => `<tr><td>${r[0]}</td><td>${r[1]}</td></tr>`).join('')}</table>` : ''}
	</div>`;
}

let devices = [];

function timeAgo(unix) {
	if (!unix) return '—';
	const s = Math.max(0, Math.round(Date.now() / 1000 - unix));
	if (s < 60) return 'just now';
	const m = Math.round(s / 60);
	if (m < 60) return m + ' min ago';
	const h = Math.round(m / 60);
	if (h < 24) return h + ' h ago';
	return Math.round(h / 24) + ' d ago';
}

function devicePhoneURL(d) {
	return (d.phone_url || (status ? status.phone_url : '')) + '&device=' + encodeURIComponent(d.id);
}

function deviceRow(d) {
	const linkBlock = d.obs_url
		? `<div class="urlbox">${d.obs_url}</div>
		   <div class="row">
			<button class="mini" data-copy="${d.obs_url}">Copy OBS URL</button>
			<button class="mini" data-qr="${d.id}">Show QR</button>
			<button class="mini ghost" onclick="openBrowser('phone')">Reconnect</button>
			<button class="mini ghost" data-remove="${d.id}">Forget (expires link)</button>
		   </div>`
		: `<div class="hint">Dynamic mode — this device gets a fresh camera link on each reconnect.</div>
		   <div class="row">
			<button class="mini" data-qr="${d.id}">Show QR</button>
			<button class="mini ghost" onclick="openBrowser('phone')">Reconnect</button>
			<button class="mini ghost" data-remove="${d.id}">Forget</button>
		   </div>`;
	return `
	<div class="panel camera-card ${d.online ? 'active' : ''}">
		<div class="camera-head">
			<div>
				<span class="camera-badge">CAM ${d.index || '—'}</span>
				<span class="camera-title">${d.name || 'Camera ' + d.index}</span>
			</div>
			<div style="display:flex;align-items:center;gap:8px;">
				<span class="muted">${d.online ? 'Online' : timeAgo(d.last_seen)}</span>
				<span class="status-dot ${d.online ? 'ok' : 'warn'}"></span>
			</div>
		</div>
		${linkBlock}
	</div>`;
}

async function loadDevices() {
	try {
		const data = await fetchJSON('/api/devices');
		devices = data.devices || [];
		$('deviceList').innerHTML = devices.length
			? devices.map(deviceRow).join('')
			: '<div class="hint">No devices yet. Connect a phone once and it appears here.</div>';
		document.querySelectorAll('#deviceList [data-copy]').forEach(btn => {
			btn.addEventListener('click', () => copyText(btn.dataset.copy));
		});
		document.querySelectorAll('#deviceList [data-qr]').forEach(btn => {
			btn.addEventListener('click', () => showDeviceQR(btn.dataset.qr));
		});
		document.querySelectorAll('#deviceList [data-remove]').forEach(btn => {
			btn.addEventListener('click', async () => {
				await fetchJSON('/api/devices?id=' + encodeURIComponent(btn.dataset.remove), { method: 'DELETE' });
				loadDevices();
			});
		});
	} catch (e) {}
}

async function loadStatus() {
	try {
		status = await fetchJSON('/api/status');
	} catch (e) { return; }

	$('ip').textContent = status.ip;
	$('port').textContent = status.port;
	$('phoneURL').textContent = status.phone_url;

	// Show every reachable LAN address so the user can tell which IP their
	// phone should use (a phone on Wi-Fi needs the Wi-Fi interface's address).
	const others = (status.lan_ips || []).filter(ip => ip && ip !== status.ip);
	const hint = $('lanHint');
	if (hint) {
		hint.textContent = others.length
			? 'Also reachable at: ' + others.join(' · ') + ' — use the one on your phone\u2019s network.'
			: 'Phone on the same Wi-Fi can use: ' + status.ip;
	}

	const cams = status.cameras || [];
	const dot = $('dot');
	const stopBtn = $('stopBtn');
	if (!status.running) {
		stopBtn.textContent = 'Start Server';
		stopBtn.classList.add('ghost');
		dot.className = 'status-dot warn';
		$('statusText').textContent = 'Server stopped';
	} else {
		stopBtn.textContent = 'Stop Server';
		stopBtn.classList.remove('ghost');
		if (cams.some(c => c.connected)) {
			dot.className = 'status-dot ok';
			const n = cams.filter(c => c.connected).length;
			$('statusText').textContent = n + ' camera' + (n > 1 ? 's' : '') + ' streaming';
		} else {
			dot.className = 'status-dot warn';
			$('statusText').textContent = 'Waiting for phones…';
		}
	}

	// Remote streaming status + relay progress.
	const rp = $('remotePanel');
	const remoteDot = $('remoteDot');
	const engine = status.relay_engine || 'chisel';
	const rs = engine === 'opentunnel' ? (status.tunnel_state || 'stopped') : status.relay_state;
	if (status.remote && status.remote_url) {
		rp.style.display = '';
		remoteDot.className = 'status-dot ok';
		$('remoteURL').textContent = status.remote_url;
		$('relayStatus').textContent = engine === 'opentunnel'
			? 'Open tunnel live — reachable from anywhere · engine opentunnel'
			: 'Relay ' + (rs === 'ready' ? 'ready' : rs) + ' · engine ' + engine;
	} else if (rs && rs !== 'stopped') {
		rp.style.display = '';
		remoteDot.className = 'status-dot warn';
		if (rs === 'starting') {
			$('relayStatus').textContent = engine === 'opentunnel'
				? 'Connecting to the open tunnel and assigning your public URL…'
				: 'Starting ' + engine + ' relay…';
		} else if (rs === 'error') {
			$('relayStatus').textContent = engine === 'opentunnel'
				? 'Open tunnel error: ' + (status.tunnel_error || 'unknown')
				: 'Relay error: ' + (status.relay_error || 'unknown');
		}
		$('remoteURL').textContent = '';
	} else {
		rp.style.display = 'none';
	}

	// Auto-fill the settings relay fields once the bundled relay is ready.
	if (rs === 'ready' && engine !== 'opentunnel' && status.relay_addr && currentCfg) {
		if (currentCfg.remote_auth && !$('setRelayAuth').value) {
			$('setRelayAuth').value = currentCfg.remote_auth;
		}
		if (!$('setRelayServer').value) {
			$('setRelayServer').value = status.relay_addr;
		}
		if (!$('setRelayHost').value) {
			$('setRelayHost').value = status.remote_host || status.ip;
		}
		updateRemotePreview();
	}
	const prog = $('relayProgress');
	if (prog) {
		if (rs === 'starting') {
			prog.textContent = engine === 'opentunnel'
				? '⏳ Connecting to the open tunnel and assigning your public URL…'
				: '⏳ Starting ' + engine + ' relay…';
		} else if (rs === 'ready') {
			prog.textContent = engine === 'opentunnel'
				? '✅ Open tunnel live — the generated URL is reachable anywhere.'
				: '✅ ' + engine + ' relay ready — address, password and ports are auto-filled.';
		} else if (rs === 'error') {
			prog.textContent = engine === 'opentunnel'
				? '⚠️ Open tunnel error: ' + (status.tunnel_error || 'unknown')
				: '⚠️ Relay error: ' + (status.relay_error || 'unknown') + ' — make sure the relay port is free.';
		} else {
			prog.textContent = '';
		}
	}

	$('cameraList').innerHTML = cams.map(cameraCard).join('') ||
		'<div class="panel hint">No phones connected yet. Open the phone URL (or scan the QR code) on an Android phone.</div>';

	document.querySelectorAll('[data-copy]').forEach(btn => {
		btn.addEventListener('click', () => copyText(btn.dataset.copy));
	});
}

async function loadInterfaces() {
	try {
		const data = await fetchJSON('/api/interfaces');
		const sel = $('ifaceSelect');
		sel.innerHTML = data.interfaces.map(i =>
			`<option value="${i.name}">${i.name} — ${i.ip}</option>`).join('');
		sel.value = status ? status.interface : '';
		const s2 = $('setIface');
		s2.innerHTML = data.interfaces.map(i =>
			`<option value="${i.name}">${i.name} — ${i.ip}</option>`).join('');
	} catch (e) {}
}

// saveInterfaceChange persists the chosen network interface (with the rest of
// the current config) so the phone URL switches to it immediately.
function saveInterfaceChange(name) {
	if (!currentCfg || !name) return;
	fetchJSON('/api/config', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(Object.assign({}, currentCfg, { preferred_interface: name })),
	}).then(() => {
		setTimeout(loadStatus, 300);
		setTimeout(loadConfig, 600);
	});
}

$('ifaceSelect').addEventListener('change', (e) => saveInterfaceChange(e.target.value));

let currentCfg = null;

function toggleRemoteFields() {
	const on = $('setRemote').checked;
	$('remoteFields').style.display = on ? '' : 'none';
	if (on) updateRemotePreview();
}

function currentEngine() {
	if ($('engOpenTunnel').classList.contains('active')) return 'opentunnel';
	if ($('engFrp').classList.contains('active')) return 'frp';
	return 'chisel';
}

function setEngine(engine) {
	$('engChisel').classList.toggle('active', engine === 'chisel');
	$('engFrp').classList.toggle('active', engine === 'frp');
	$('engOpenTunnel').classList.toggle('active', engine === 'opentunnel');
	const isTunnel = engine === 'opentunnel';
	// The bundled-relay fields (server, password, host) are chisel/frp only.
	for (const id of ['setRelayServer', 'setRelayAuth', 'setRelayHost']) {
		$(id).closest('.field').style.display = isTunnel ? 'none' : '';
	}
	setRemotePorts(currentCfg);
	updateRemotePreview();
}

function updateRemotePreview() {
	if (currentEngine() === 'opentunnel') {
		const url = status && status.tunnel_url ? status.tunnel_url : (status && status.remote_url ? status.remote_url : '');
		$('remotePreview').textContent = url || '…assigned by the open tunnel when streaming starts';
		return;
	}
	const server = $('setRelayServer').value.trim();
	const host = $('setRelayHost').value.trim() || server.split(':')[0];
	const httpPort = currentCfg && currentCfg.remote_http_port;
	if (host && httpPort) {
		$('remotePreview').textContent = 'https://' + host + ':' + httpPort;
	} else {
		$('remotePreview').innerHTML = '&hellip;';
	}
}

function setRemotePorts(cfg) {
	const el = $('remotePortsInfo');
	if (!el) return;
	if (cfg && currentEngine() !== 'opentunnel' && cfg.remote_http_port && cfg.remote_media_port) {
		el.textContent = 'Ports: ' + cfg.remote_http_port + ' (pages/signaling) · ' + cfg.remote_media_port + ' (video)';
	} else {
		el.textContent = '';
	}
}

async function loadConfig() {
	try {
		const cfg = await fetchJSON('/api/config');
		currentCfg = cfg;
		$('setPort').value = cfg.preferred_port;
		$('setRes').value = cfg.default_resolution;
		$('setFps').value = cfg.default_fps;
		$('setDomain').value = cfg.domain || '';
		$('setStatic').checked = cfg.url_mode !== 'dynamic';
		$('setRemote').checked = !!cfg.remote_enabled;
		$('setRelayServer').value = cfg.remote_server || '';
		$('setRelayAuth').value = cfg.remote_auth || '';
		$('setRelayHost').value = cfg.remote_host || '';
		setEngine(cfg.remote_engine || 'chisel');
		setRemotePorts(cfg);
		toggleRemoteFields();
	} catch (e) {}
}

const HELP_HTML = `
<h2 style="display:flex;justify-content:space-between;align-items:center;">
	<span>Help</span>
	<button class="ghost" style="line-height:1;padding:4px 10px;" onclick="closeModal('helpModal')" title="Close">&#10005;</button>
</h2>
<h3>Step 1 — Connect both devices</h3>
<p>Connect each Android phone and this computer to the <b>same</b> Wi-Fi/LAN network.</p>
<p>Phone on Wi-Fi + computer on Ethernet is fine, as long as both are on the same LAN.</p>
<div class="warn-banner">
Your network topology works fine as long as every device is on the same subnet (e.g. 192.168.1.x).
A Wi-Fi extender connected to the router and the computer connected to the extender is supported,
provided the extender is in <b>Repeater / Access-Point / Bridge mode</b> (not NAT/Router mode) and
<b>AP/client isolation</b> is disabled on the router and extender.
</div>
<h3>Step 2 — Open the phone URL</h3>
<p>Open the <b>Phone URL</b> shown on the main page in Android Chrome. You can scan the QR code with the phone camera app.</p>
<p>Each phone that connects is assigned a <b>camera number</b> (CAM 1, CAM 2, ...) shown in the dashboard.</p>
<h3>Step 3 — Allow camera permission</h3>
<p>Chrome will show a security warning for the self-signed certificate once. Tap <code>Advanced</code> &rarr; <code>Proceed</code>.</p>
<p>Then tap <code>Allow</code> when Chrome asks for camera permission.</p>
<h3>Step 4 — Start camera</h3>
<p>Tap <code>Start Camera</code>. For best OBS results, rotate your phone horizontally (landscape).</p>
<h3>Step 5 — Configure OBS</h3>
<ol>
<li>Open OBS.</li>
<li>Sources &rarr; <code>+</code> &rarr; <code>Browser</code>.</li>
<li>Paste the <b>OBS URL</b> for the matching camera number.</li>
<li>Set <b>Width: 1280</b>, <b>Height: 720</b>, click OK.</li>
</ol>
<p>The phone camera should appear in OBS.</p>
<h3>Windows Firewall</h3>
<p>If the phone cannot reach the computer, allow this application on <b>private</b> networks when Windows Firewall asks,
or add an inbound rule manually:</p>
<p>Windows Security &rarr; Windows Defender Firewall &rarr; Advanced settings &rarr; Inbound Rules &rarr; New Rule &rarr; Port &rarr; TCP &rarr; (the port shown above).</p>
<h3>Troubleshooting</h3>
<ul>
<li><b>Phone cannot open URL:</b> both on same LAN &middot; firewall &middot; correct IP/port &middot; VPN off &middot; guest Wi-Fi / AP isolation off &middot; extender in bridge mode.</li>
<li><b>Camera permission denied:</b> Chrome &rarr; site settings &rarr; camera &rarr; reset, then reload.</li>
<li><b>OBS shows black screen:</b> phone connected &middot; camera started &middot; correct OBS URL for that camera number &middot; check Browser Source dimensions.</li>
<li><b>Video slow:</b> use 5 GHz Wi-Fi &middot; move phone closer &middot; use 720p/30fps &middot; reduce congestion.</li>
<li><b>Wrong IP:</b> choose the correct network interface in Settings.</li>
</ul>
`;

let qrURLValue = '';

function showQRModal() {
	$('qrImg').src = '/qr?t=' + Date.now();
	$('qrURL').textContent = qrURLValue;
	openModal('qrModal');
}

function showDeviceQR(deviceId) {
	const dev = devices.find(d => d.id === deviceId);
	qrURLValue = devicePhoneURL(dev || { id: deviceId });
	$('qrImg').src = '/qr?device=' + encodeURIComponent(deviceId) + '&t=' + Date.now();
	$('qrURL').textContent = qrURLValue;
	$('qrHeading').textContent = 'SCAN TO RECONNECT CAMERA';
	$('qrHint').textContent = 'This QR is tied to this device — scanning it reconnects the phone to the same camera. Safe to share; it never changes.';
	openModal('qrModal');
}

$('qrBtn').addEventListener('click', () => {
	qrURLValue = status ? status.phone_url : '';
	$('qrHeading').textContent = 'SCAN WITH YOUR ANDROID PHONE';
	$('qrHint').textContent = 'Connect your phone to the same Wi-Fi network, then scan this code with your camera app:';
	showQRModal();
});
$('qrCopy').addEventListener('click', () => copyText(qrURLValue));

$('copyPhone').addEventListener('click', () => copyText(status ? status.phone_url : ''));
$('openPhone').addEventListener('click', () => openBrowser('phone'));

$('helpBtn').addEventListener('click', () => { $('helpContent').innerHTML = HELP_HTML; openModal('helpModal'); });

$('settingsBtn').addEventListener('click', () => {
	loadConfig();
	loadInterfaces();
	openModal('settingsModal');
});

$('saveSettings').addEventListener('click', async () => {
	const body = {
		preferred_port: parseInt($('setPort').value, 10) || 8765,
		preferred_interface: $('setIface').value,
		default_resolution: $('setRes').value,
		default_fps: parseInt($('setFps').value, 10) || 30,
		domain: $('setDomain').value.trim(),
		url_mode: $('setStatic').checked ? 'static' : 'dynamic',
		remote_enabled: $('setRemote').checked,
		remote_engine: currentEngine(),
		remote_server: $('setRelayServer').value.trim(),
		remote_auth: $('setRelayAuth').value.trim(),
		remote_host: $('setRelayHost').value.trim(),
		remote_relay_port: currentCfg ? currentCfg.remote_relay_port : 0,
	};
	await fetchJSON('/api/config', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(body),
	});
	closeModal('settingsModal');
});

$('setRemote').addEventListener('change', toggleRemoteFields);
$('setRelayServer').addEventListener('input', updateRemotePreview);
$('setRelayHost').addEventListener('input', updateRemotePreview);
$('engChisel').addEventListener('click', () => setEngine('chisel'));
$('engFrp').addEventListener('click', () => setEngine('frp'));
$('engOpenTunnel').addEventListener('click', () => setEngine('opentunnel'));

$('copyRemote').addEventListener('click', () => copyText($('remoteURL').textContent));

$('stopBtn').addEventListener('click', async () => {
	const running = status && status.running;
	await fetchJSON(running ? '/api/stop' : '/api/start', { method: 'POST' });
	setTimeout(loadStatus, 300);
});

setInterval(loadStatus, 1000);
setInterval(loadDevices, 5000);
loadStatus();
loadDevices();
loadInterfaces();