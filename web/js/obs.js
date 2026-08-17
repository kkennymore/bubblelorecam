const params = new URLSearchParams(location.search);
const token = params.get('token') || '';
const camera = params.get('camera') || '1';
const viewerName = params.get('name') || '';
let pc = null;
let ws = null;

const video = document.getElementById('video');
const overlay = document.getElementById('overlay');
const live = document.getElementById('live');
if (live) {
	document.getElementById('liveCam').textContent = camera;
	live.style.display = 'flex';
}

function showOverlay(text) {
	overlay.textContent = text + ' — Camera ' + camera;
	overlay.style.display = 'flex';
	if (live) live.style.display = 'none';
}
function hideOverlay() {
	overlay.style.display = 'none';
	if (live) live.style.display = 'flex';
}

function wsURL() {
	let url = (location.protocol === 'https:' ? 'wss://' : 'ws://') +
		location.host + '/ws/obs?token=' + encodeURIComponent(token) +
		'&camera=' + encodeURIComponent(camera);
	if (viewerName) url += '&name=' + encodeURIComponent(viewerName);
	return url;
}

function wsSend(msg) {
	if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
}

async function handleOffer(sdp) {
	if (!pc) {
		pc = new RTCPeerConnection();
		pc.ontrack = (ev) => {
			video.srcObject = ev.streams[0];
			hideOverlay();
			video.play().catch(() => {});
		};
		pc.onicecandidate = (e) => {
			if (e.candidate) wsSend({ type: 'ice', candidate: e.candidate.toJSON() });
		};
		pc.onconnectionstatechange = () => {
			if (pc.connectionState === 'disconnected' || pc.connectionState === 'failed') {
				showOverlay('Waiting for phone…');
			} else if (pc.connectionState === 'connected') {
				hideOverlay();
			}
		};
	}
	await pc.setRemoteDescription({ type: 'offer', sdp });
	const answer = await pc.createAnswer();
	await pc.setLocalDescription(answer);
	wsSend({ type: 'answer', sdp: pc.localDescription.sdp });
}

function teardownPeer() {
	if (pc) { try { pc.close(); } catch (e) {} pc = null; }
	video.srcObject = null;
}

function reconnect(delay) {
	teardownPeer();
	if (ws) {
		ws.onclose = null;
		ws.onerror = null;
		ws.onmessage = null;
		try { ws.close(); } catch (e) {}
		ws = null;
	}
	setTimeout(connect, delay);
}

function connect() {
	ws = new WebSocket(wsURL());
	ws.onopen = () => showOverlay('Waiting for phone…');
	ws.onmessage = async (ev) => {
		const msg = JSON.parse(ev.data);
		if (msg.type === 'offer') {
			await handleOffer(msg.sdp);
		} else if (msg.type === 'ice' && msg.candidate) {
			if (pc) await pc.addIceCandidate(msg.candidate);
		} else if (msg.type === 'waiting') {
			teardownPeer();
			showOverlay(msg.message || 'Waiting for phone…');
		} else if (msg.type === 'error') {
			showOverlay(msg.message || 'Connection Error');
		}
	};
	ws.onclose = () => {
		teardownPeer();
		showOverlay('Disconnected — reconnecting…');
		setTimeout(connect, 2000);
	};
	ws.onerror = () => showOverlay('Connection Error');
}

// Self-heal watchdog: recreate the peer + signaling exactly like refreshing
// the OBS scene — but automatically. Two failure modes are covered:
//   1. The peer dies (disconnected/failed) while the WebSocket is still open
//      (e.g. the relay dropped the writer) — reconnect after a short grace.
//   2. The video freezes while connected (decode desync the periodic keyframes
//      didn't recover) — reconnect.
// Hidden browser sources (visibilityState !== 'visible') are skipped so OBS
// scene switching can't cause reconnect churn.
let lastProgressAt = Date.now();
video.addEventListener('timeupdate', () => { lastProgressAt = Date.now(); });
setInterval(() => {
	if (document.visibilityState !== 'visible') return;
	if (!pc || !ws || ws.readyState !== WebSocket.OPEN) return;
	const st = pc.connectionState;
	if (st === 'disconnected' || st === 'failed') {
		showOverlay('Recovering connection…');
		reconnect(400);
		return;
	}
	if (st === 'connected' && Date.now() - lastProgressAt > 4000) {
		showOverlay('Recovering connection…');
		reconnect(400);
	}
}, 1000);

connect();