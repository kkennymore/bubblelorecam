const $ = (id) => document.getElementById(id);
const params = new URLSearchParams(location.search);
const token = params.get('token') || '';
const forcedDevice = params.get('device') || '';
const viewMode = params.get('view') === '1';

const DEVICE_KEY = 'bubblelorecam_device_id';
function deviceID() {
	try {
		let id = forcedDevice || localStorage.getItem(DEVICE_KEY);
		if (!id) {
			id = (window.crypto && crypto.randomUUID)
				? crypto.randomUUID()
				: 'dev-' + Math.random().toString(36).slice(2) + Date.now().toString(36);
			// Persist the generated id so a page reload reuses the same device
			// (and the same camera slot) instead of creating a brand-new one.
			localStorage.setItem(DEVICE_KEY, id);
		}
		if (forcedDevice) localStorage.setItem(DEVICE_KEY, id);
		return id;
	} catch (e) {
		return forcedDevice || 'dev-' + Math.random().toString(36).slice(2) + Date.now().toString(36);
	}
}

let pc = null;
let rawStream = null;
let processedStream = null;
let processedTrack = null;
let sourceVideo = null;
let canvas = null;
let ctx = null;
let maskCanvas = null;
let maskCtx = null;
let rafId = 0;
let ws = null;
let started = false;
let facing = 'environment';
let orientation = 'portrait';
let statsTimer = null;
let statsLastBytes = 0;
let statsLastTs = 0;

// Tracks whether the current signaling session has an offer in flight. It is
// reset on every WS (re)connect so a fresh server session gets re-offered when
// the camera is already running (e.g. after a tunnel/connection drop).
let offerSentForSession = false;

// Overlay timer ("Timer in OBS" setting). Persisted so it survives reloads.
const TIMER_KEY = 'bubblelorecam_timer_obs';
let timerInObs = (function () {
	try { return localStorage.getItem(TIMER_KEY) === '1'; } catch (e) { return false; }
})();
let timerStart = 0;
let timerInt = null;

// Self-heal watchdog state.
let lastCameraFrameAt = 0;
let cameraWatchInt = null;
let lastRecoverAt = 0;
let recoverGen = 0;

// Live viewers (server pushes {type:'viewers'} whenever someone joins/leaves).
let viewerCount = 0;
let viewerList = [];

// Digital zoom state.
let zoomLevel = 1;
let zoomCaps = null;

// Screen wake lock keeps the browser from suspending the page mid-stream.
let wakeLock = null;

const effects = {
	brightness: 100,
	contrast: 100,
	saturation: 100,
	hue: 0,
	preset: 'none',
	rotate: 0,
	mirror: false,
	flip: false,
	background: 'none',
	keyColor: '#00ff00',
	tolerance: 60,
	bgColor: '#000000',
};

const PRESETS = {
	vivid: 'saturate(150%) contrast(115%)',
	warm: 'sepia(30%) saturate(130%) hue-rotate(-15deg)',
	cool: 'saturate(115%) hue-rotate(12deg)',
	sepia: 'sepia(70%)',
	bw: 'grayscale(100%) contrast(110%)',
	invert: 'invert(100%)',
	vintage: 'sepia(45%) contrast(85%) brightness(105%)',
};

function setStatus(text, cls) {
	const dot = $('dot');
	$('status').textContent = text;
	dot.className = 'status-dot ' + (cls || 'warn');
}

function wsURL() {
	return (location.protocol === 'https:' ? 'wss://' : 'ws://') +
		location.host + '/ws/camera?token=' + encodeURIComponent(token) +
		'&device=' + encodeURIComponent(deviceID());
}

function wsSend(msg) {
	if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
}

function connectWS() {
	// Idempotent: never open a second socket while one is already up. Without
	// this guard, startCamera() (or a fast page load + start) created a second
	// WebSocket while the first was still CONNECTING, so the server allocated a
	// fresh camera slot for each socket — the "multiple cams" symptom.
	if (ws && (ws.readyState === WebSocket.CONNECTING || ws.readyState === WebSocket.OPEN)) return;
	ws = new WebSocket(wsURL());
	offerSentForSession = false;
	ws.onopen = () => {
		setStatus('Connected to server', 'ok');
		// If this is a fresh session while the camera is already running, push
		// the offer again so the server's new slot gets the stream immediately.
		reofferForSession();
	};
	ws.onmessage = async (ev) => {
		const msg = JSON.parse(ev.data);
		if (msg.type === 'ready') {
			setStatus('Camera ' + (msg.index || 1), 'ok');
		} else if (msg.type === 'viewers') {
			updateViewers(msg.viewer_count || 0, msg.viewers || []);
		} else if (msg.type === 'answer') {
			if (!pc) return;
			await pc.setRemoteDescription({ type: 'answer', sdp: msg.sdp });
		} else if (msg.type === 'ice' && msg.candidate) {
			if (pc) await pc.addIceCandidate(msg.candidate);
		} else if (msg.type === 'error') {
			setStatus(msg.message || 'Connection Error', 'err');
		}
	};
	ws.onclose = () => {
		if (started) setStatus('Connection Error — reconnecting', 'err');
		setTimeout(() => { if (started) connectWS(); }, 2000);
	};
	ws.onerror = () => { if (started) setStatus('Connection Error', 'err'); };
}

// reofferForSession re-sends the existing offer once per freshly opened session
// so viewers reconnect after a signaling drop without a full camera restart. If
// the peer is gone it falls back to a full restart.
function reofferForSession() {
	if (!started || offerSentForSession) return;
	if (!pc || pc.connectionState === 'closed' || pc.connectionState === 'failed' ||
		!pc.localDescription || !pc.localDescription.sdp) {
		restartSession();
		return;
	}
	offerSentForSession = true;
	wsSend({ type: 'offer', sdp: pc.localDescription.sdp });
}

// restartSession tears down and re-starts the whole camera pipeline on a fresh
// session (used when the old peer is dead and cannot be re-offered).
async function restartSession() {
	if (!started) return;
	const gen = ++recoverGen;
	setStatus('Reconnecting…', 'warn');
	await stopCamera();
	setTimeout(() => { if (gen !== recoverGen) return; startCamera(); }, 300);
}

async function acquireStream() {
	const [w, h] = $('resolution').value.split('x').map(Number);
	const fps = parseInt($('fps').value, 10);
	// max caps the sensor so a phone doesn't capture 4K for a 720p stream; the
	// canvas downscales the rest, so the encoder only ever sees the target size.
	const base = {
		facingMode: facing,
		width: { ideal: w, max: w },
		height: { ideal: h, max: h },
		frameRate: { ideal: fps, max: fps },
	};
	try {
		return await navigator.mediaDevices.getUserMedia({ video: base, audio: false });
	} catch (e) {
		// Fall back to ideal-only constraints in case the camera rejects max.
		try {
			return await navigator.mediaDevices.getUserMedia({
				video: {
					facingMode: facing,
					width: { ideal: w },
					height: { ideal: h },
					frameRate: { ideal: fps },
				},
				audio: false,
			});
		} catch (e2) {
			if (e2 && (e2.name === 'NotAllowedError' || e2.name === 'PermissionDeniedError')) {
				setStatus('Camera Permission Denied', 'err');
			} else if (e2 && (e2.name === 'NotFoundError' || e2.name === 'OverconstrainedError')) {
				setStatus('No compatible camera found', 'err');
			} else {
				setStatus('Connection Error: ' + (e2 && e2.message ? e2.message : e2), 'err');
			}
			return null;
		}
	}
}

// ---- Real-time effects pipeline -----------------------------------------
// The raw camera is painted to a canvas every frame with quality filters,
// transforms and (optionally) a chroma-keyed background. canvas.captureStream
// feeds the WebRTC peer, so effects are visible on the phone AND in OBS.

function effectiveRotate() {
	return ((effects.rotate % 360) + 360) % 360;
}

function isSideways() {
	const r = effectiveRotate();
	return r === 90 || r === 270;
}

function targetSize() {
	const [w, h] = $('resolution').value.split('x').map(Number);
	return isSideways() ? [h, w] : [w, h];
}

// The canvas is always exactly the selected output resolution (never the
// camera's native size), so a 4K phone sensor is downscaled once here instead
// of encoding 4K — a massive CPU/bitrate saving.
function setupCanvas(W, H) {
	if (!canvas) {
		canvas = document.createElement('canvas');
		ctx = canvas.getContext('2d');
	}
	if (canvas.width !== W || canvas.height !== H) {
		canvas.width = W;
		canvas.height = H;
	}
}

function coverRect(vw, vh, W, H) {
	const scale = isSideways() ? Math.max(H / vw, W / vh) : Math.max(W / vw, H / vh);
	return { dw: vw * scale, dh: vh * scale };
}

function buildFilter() {
	const e = effects;
	const parts = [
		`brightness(${e.brightness}%)`,
		`contrast(${e.contrast}%)`,
		`saturate(${e.saturation}%)`,
	];
	if (e.hue !== 0) parts.push(`hue-rotate(${e.hue}deg)`);
	if (PRESETS[e.preset]) parts.push(PRESETS[e.preset]);
	return parts.join(' ');
}

function hexToRgb(hex) {
	const h = hex.replace('#', '');
	return { r: parseInt(h.slice(0, 2), 16), g: parseInt(h.slice(2, 4), 16), b: parseInt(h.slice(4, 6), 16) };
}

function shade(hex, factor) {
	const c = hexToRgb(hex);
	const f = (v) => Math.max(0, Math.min(255, Math.round(v * factor)));
	return `rgb(${f(c.r)},${f(c.g)},${f(c.b)})`;
}

function fillBackground(W, H) {
	const g = ctx.createLinearGradient(0, 0, 0, H);
	g.addColorStop(0, effects.bgColor);
	g.addColorStop(1, shade(effects.bgColor, 0.45));
	ctx.fillStyle = g;
	ctx.fillRect(0, 0, W, H);
}

// buildMask keys out the selected color and returns a canvas whose alpha is
// opaque where the subject is. Sampling is done at half resolution for speed.
function buildMask(video, dw, dh) {
	const key = hexToRgb(effects.keyColor);
	const tol = effects.tolerance;
	if (!maskCanvas) {
		maskCanvas = document.createElement('canvas');
		maskCtx = maskCanvas.getContext('2d', { willReadFrequently: true });
	}
	const mw = Math.max(2, Math.round(dw / 2));
	const mh = Math.max(2, Math.round(dh / 2));
	maskCanvas.width = mw;
	maskCanvas.height = mh;
	maskCtx.clearRect(0, 0, mw, mh);
	maskCtx.drawImage(video, 0, 0, mw, mh);
	const img = maskCtx.getImageData(0, 0, mw, mh);
	const d = img.data;
	for (let i = 0; i < d.length; i += 4) {
		const dist = Math.abs(d[i] - key.r) + Math.abs(d[i + 1] - key.g) + Math.abs(d[i + 2] - key.b);
		d[i + 3] = dist < tol ? 0 : 255;
	}
	maskCtx.putImageData(img, 0, 0);
	return maskCanvas;
}

let lastFrameTs = 0;
let lastRenderAt = 0;

function render(ts) {
	rafId = requestAnimationFrame(render);
	if (!started || !sourceVideo || !canvas) return;
	if (sourceVideo.readyState < 2) return;
	const vw = sourceVideo.videoWidth;
	const vh = sourceVideo.videoHeight;
	if (!vw || !vh) return;

	// Throttle to the target FPS instead of burning every rAF (60fps) cycle.
	const fps = parseInt($('fps').value, 10) || 30;
	const interval = 1000 / fps;
	if (ts - lastFrameTs < interval - 1) return;
	lastFrameTs = ts;
	lastRenderAt = performance.now();

	const [W, H] = targetSize();
	setupCanvas(W, H);
	const keyed = effects.background !== 'none';
	const cover = coverRect(vw, vh, W, H);

	ctx.save();
	ctx.clearRect(0, 0, W, H);

	if (keyed) {
		ctx.filter = 'none';
		fillBackground(W, H);
	}

	ctx.translate(W / 2, H / 2);
	ctx.rotate(effectiveRotate() * Math.PI / 180);
	if (effects.mirror) ctx.scale(-1, 1);
	if (effects.flip) ctx.scale(1, -1);

	ctx.filter = buildFilter();
	ctx.drawImage(sourceVideo, -cover.dw / 2, -cover.dh / 2, cover.dw, cover.dh);

	if (keyed) {
		const mask = buildMask(sourceVideo, cover.dw, cover.dh);
		ctx.filter = 'none';
		ctx.globalCompositeOperation = 'destination-in';
		ctx.drawImage(mask, -cover.dw / 2, -cover.dh / 2, cover.dw, cover.dh);
		ctx.globalCompositeOperation = 'source-over';
	}

	ctx.restore();

	if (timerInObs) drawTimer();
}

function fmtTime(ms) {
	const t = Math.max(0, Math.floor(ms / 1000));
	const h = Math.floor(t / 3600);
	const m = Math.floor((t % 3600) / 60);
	const s = t % 60;
	const pad = (n) => String(n).padStart(2, '0');
	return h > 0 ? pad(h) + ':' + pad(m) + ':' + pad(s) : pad(m) + ':' + pad(s);
}

function elapsedMs() { return timerStart ? Date.now() - timerStart : 0; }

function updateTimer() {
	const el = $('timerOverlay');
	if (el) el.textContent = fmtTime(elapsedMs());
}

function startTimerUI() {
	timerStart = Date.now();
	updateTimer();
	clearInterval(timerInt);
	timerInt = setInterval(updateTimer, 1000);
	// The phone's timer pill mirrors the "Timer in OBS" switch: it is only
	// visible when the switch is on (which also bakes it into the stream).
	syncTimerOverlay();
}

function syncTimerOverlay() {
	const el = $('timerOverlay');
	if (!el) return;
	el.classList.toggle('visible', timerInObs && started);
}

function stopTimerUI() {
	clearInterval(timerInt);
	timerInt = null;
	timerStart = 0;
	const el = $('timerOverlay');
	if (el) el.classList.remove('visible');
}

// drawTimer paints the elapsed-time pill into the canvas so OBS sees it.
function drawTimer() {
	if (!canvas || !ctx || !timerStart) return;
	const W = canvas.width;
	const fs = Math.max(26, Math.round(W * 0.05));
	const text = fmtTime(elapsedMs());
	ctx.save();
	ctx.textAlign = 'center';
	ctx.textBaseline = 'alphabetic';
	ctx.font = "800 " + fs + "px 'Segoe UI', system-ui, sans-serif";
	const tw = ctx.measureText(text).width;
	const pw = tw + fs * 0.8;
	const ph = fs * 1.4;
	const px = W / 2 - pw / 2;
	const py = fs * 0.3;
	ctx.fillStyle = 'rgba(0,0,0,.45)';
	ctx.beginPath();
	if (typeof ctx.roundRect === 'function') {
		ctx.roundRect(px, py, pw, ph, ph / 2);
	} else {
		ctx.rect(px, py, pw, ph);
	}
	ctx.fill();
	ctx.fillStyle = '#fff';
	ctx.shadowColor = 'rgba(0,0,0,.8)';
	ctx.shadowBlur = 4;
	ctx.fillText(text, W / 2, py + fs * 1.05);
	ctx.restore();
}

function startRender() {
	cancelAnimationFrame(rafId);
	lastFrameTs = 0;
	render(0);
}

// ---- Output pipeline selection -------------------------------------------
// When no effects are active the canvas is bypassed entirely: the raw camera
// track feeds the encoder directly (zero extra work). Enabling any effect
// switches to the canvas pipeline so the effect applies to the stream.

function effectsTrivial() {
	const e = effects;
	return e.rotate === 0 && !e.mirror && !e.flip && e.background === 'none' &&
		e.preset === 'none' && e.brightness === 100 && e.contrast === 100 &&
		e.saturation === 100 && e.hue === 0;
}

function useEffects() { return !effectsTrivial(); }

// The canvas pipeline is required for effects OR for baking the timer into
// the stream; otherwise the raw track feeds the encoder directly.
function needsCanvas() { return useEffects() || timerInObs; }

function stopProcessed() {
	cancelAnimationFrame(rafId);
	if (processedStream) {
		processedStream.getTracks().forEach(t => t.stop());
		processedStream = null;
	}
	processedTrack = null;
}

function startProcessed() {
	if (processedStream) return processedTrack;
	const [W, H] = targetSize();
	setupCanvas(W, H);
	processedStream = canvas.captureStream(parseInt($('fps').value, 10));
	processedTrack = processedStream.getVideoTracks()[0];
	$('preview').srcObject = processedStream;
	startRender();
	return processedTrack;
}

// currentVideoTrack returns the track the peer should send right now,
// creating/tearing down the canvas pipeline as needed.
function currentVideoTrack() {
	const raw = rawStream.getVideoTracks()[0];
	if (needsCanvas()) return startProcessed();
	stopProcessed();
	return raw;
}

async function applyPipeline() {
	if (!started || !pc) return;
	const target = currentVideoTrack();
	let changed = false;
	for (const sender of pc.getSenders()) {
		if (sender.track && sender.track.kind === 'video' && sender.track !== target) {
			await sender.replaceTrack(target);
			changed = true;
		}
	}
	if (changed) applyEncoderParams(target, parseInt($('fps').value, 10) || 30);
	setStatus('Connected — Streaming', 'ok');
}

// ---- Peer connection -----------------------------------------------------

// preferCodecs orders the negotiated video codecs so the phone uses H.264
// (hardware-encoded on virtually every Android device) instead of VP8/VP9
// software encoding — much faster and far lower power, especially on LAN.
function preferCodecs(pc) {
	try {
		const cap = RTCRtpSender.getCapabilities('video');
		if (!cap || !cap.codecs) return;
		const order = ['video/H264', 'video/VP9', 'video/VP8'];
		const chosen = [], rest = [];
		for (const c of cap.codecs) {
			(order.find(o => c.mimeType.toLowerCase() === o) ? chosen : rest).push(c);
		}
		for (const t of pc.getTransceivers()) {
			if (t.sender && t.sender.track && t.sender.track.kind === 'video') {
				try { t.setCodecPreferences(chosen.concat(rest)); } catch (e) {}
			}
		}
	} catch (e) {}
}

// applyEncoderParams caps bitrate/framerate for the output resolution and
// prefers frame-rate stability over resolution, so motion stays smooth and the
// phone never over-provisions bandwidth on a LAN.
async function applyEncoderParams(track, fps) {
	try {
		track.contentHint = 'motion';
		const params = track.getParameters();
		const enc = params.encodings && params.encodings[0];
		if (!enc) return;
		const [w, h] = $('resolution').value.split('x').map(Number);
		const area = w * h;
		const kbps = area <= 640 * 480 ? 1200 : area <= 1280 * 720 ? 3000 : 6000;
		enc.maxBitrate = kbps * 1000;
		enc.maxFramerate = fps;
		params.degradationPreference = 'maintain-framerate';
		await track.setParameters(params);
	} catch (e) {}
}

function createPeer(stream) {
	pc = new RTCPeerConnection({
		iceServers: [
			{ urls: ['stun:stun.l.google.com:19302', 'stun:stun1.l.google.com:19302'] },
		],
	});
	pc.onicecandidate = (e) => {
		if (e.candidate) wsSend({ type: 'ice', candidate: e.candidate.toJSON() });
	};
	pc.onconnectionstatechange = () => {
		if (pc.connectionState === 'connected') setStatus('Connected — Streaming', 'ok');
		else if (pc.connectionState === 'failed') setStatus('Connection Error', 'err');
		else if (pc.connectionState === 'disconnected') setStatus('Disconnected', 'warn');
	};
	stream.getTracks().forEach(t => pc.addTrack(t, stream));
	preferCodecs(pc);
	return pc;
}

async function startCamera() {
	if (!ws || ws.readyState !== WebSocket.OPEN) connectWS();
	await new Promise(r => setTimeout(r, 300));

	const raw = await acquireStream();
	if (!raw || raw.getVideoTracks().length === 0) {
		if (raw) setStatus('No camera available', 'err');
		return;
	}
	rawStream = raw;

	sourceVideo = document.createElement('video');
	sourceVideo.muted = true;
	sourceVideo.playsInline = true;
	sourceVideo.autoplay = true;
	sourceVideo.srcObject = rawStream;
	await sourceVideo.play().catch(() => {});

	let sendStream;
	if (needsCanvas()) {
		sendStream = startProcessed();
	} else {
		stopProcessed();
		sendStream = rawStream;
		$('preview').srcObject = rawStream;
	}
	createPeer(sendStream);
	applyEncoderParams(needsCanvas() ? processedTrack : rawStream.getVideoTracks()[0], parseInt($('fps').value, 10) || 30);

	const offer = await pc.createOffer();
	await pc.setLocalDescription(offer);
	// Only mark the offer as sent if the socket is actually open; if it is
	// still connecting, ws.onopen will push it once the session comes up.
	offerSentForSession = false;
	if (ws && ws.readyState === WebSocket.OPEN) {
		wsSend({ type: 'offer', sdp: pc.localDescription.sdp });
		offerSentForSession = true;
	}

	torchSupportCheck();
	zoomSetup();
	startCameraWatch();
	startTimerUI();
	setRecUI(true);
	started = true;
	setStatus('Starting…', '');
	statsTimer = setInterval(sendStats, 2000);
	acquireWakeLock();
}

// swapSource keeps the peer connection and effects pipeline alive: it only
// replaces the raw camera stream feeding the canvas, so switching cameras or
// changing resolution never disconnects the stream.
async function swapSource() {
	if (!started || !pc) return false;
	const raw = await acquireStream();
	if (!raw || raw.getVideoTracks().length === 0) {
		if (raw) setStatus('No camera available', 'err');
		return false;
	}
	if (rawStream) rawStream.getTracks().forEach(t => t.stop());
	rawStream = raw;
	sourceVideo.srcObject = rawStream;
	await sourceVideo.play().catch(() => {});

	torchSupportCheck();
	zoomSetup();
	watchCameraFrames();

	// The peer connection and effects pipeline stay alive; only the fed track
	// changes (raw camera or the canvas stream), so nothing ever renegotiates.
	await applyPipeline();
	setStatus('Connected — Streaming', 'ok');
	return true;
}

async function stopCamera() {
	started = false;
	cancelAnimationFrame(rafId);
	clearInterval(statsTimer);
	statsTimer = null;
	statsLastBytes = 0; statsLastTs = 0;
	if (processedStream) processedStream.getTracks().forEach(t => t.stop());
	processedStream = null;
	processedTrack = null;
	if (pc) { pc.close(); pc = null; }
	if (rawStream) rawStream.getTracks().forEach(t => t.stop());
	rawStream = null;
	if (sourceVideo) { sourceVideo.srcObject = null; sourceVideo = null; }
	canvas = null; ctx = null; maskCanvas = null; maskCtx = null;
	$('preview').srcObject = null;
	stopCameraWatch();
	stopTimerUI();
	setRecUI(false);
	releaseWakeLock();
	setStatus('Disconnected', 'warn');
	wsSend({ type: 'stop' });
}

function setRecUI(rec) {
	const btn = $('btnStart');
	btn.classList.toggle('rec', rec);
	$('iconPlay').style.display = rec ? 'none' : 'block';
	$('iconStop').style.display = rec ? 'block' : 'none';
	btn.title = rec ? 'Stop camera' : 'Start camera';
	const dp = $('deckPower');
	if (dp) {
		dp.textContent = rec ? '● REC' : 'STANDBY';
		dp.classList.toggle('on', rec);
	}
}

async function switchCamera() {
	facing = facing === 'environment' ? 'user' : 'environment';
	if (started) {
		if (!(await swapSource())) {
			facing = facing === 'environment' ? 'user' : 'environment';
		}
	} else {
		setStatus('Camera: ' + (facing === 'environment' ? 'Rear' : 'Front'));
	}
}

async function rotateOrientation() {
	orientation = orientation === 'portrait' ? 'landscape' : 'portrait';
	const landscape = orientation === 'landscape';
	const locked = await tryLockOrientation(landscape);
	if (locked) {
		document.body.classList.add('os-rotated');
		document.body.classList.toggle('landscape', landscape);
	} else {
		document.body.classList.remove('os-rotated');
		document.body.classList.toggle('landscape', landscape);
	}
	setStatus(landscape ? 'Landscape mode' : 'Portrait mode', '');
}

async function tryLockOrientation(landscape) {
	if (screen.orientation && typeof screen.orientation.lock === 'function') {
		try {
			await screen.orientation.lock(landscape ? 'landscape' : 'portrait');
			return true;
		} catch (e) {
			return false;
		}
	}
	return false;
}

async function sendStats() {
	if (!pc) return;
	try {
		const stats = await pc.getStats();
		let bitrate = 0, fps = 0, width = 0, height = 0, rtt = 0, codec = '';
		stats.forEach((s) => {
			if (s.type === 'outbound-rtp' && s.kind === 'video') {
				if (statsLastBytes > 0 && s.timestamp > statsLastTs) {
					bitrate = ((s.bytesSent - statsLastBytes) * 8) / ((s.timestamp - statsLastTs) / 1000) / 1024;
				}
				statsLastBytes = s.bytesSent;
				statsLastTs = s.timestamp;
				fps = s.framesPerSecond || 0;
				if (s.frameWidth) { width = s.frameWidth; height = s.frameHeight; }
				if (s.codecId && stats.has(s.codecId)) {
					const c = stats.get(s.codecId);
					if (c && c.mimeType) codec = c.mimeType.replace('video/', '');
				}
			}
			if (s.type === 'candidate-pair' && s.state === 'succeeded' && s.currentRoundTripTime) {
				rtt = s.currentRoundTripTime * 1000;
			}
		});
		wsSend({
			type: 'stats',
			bitrate: bitrate,
			fps: fps,
			width: width,
			height: height,
			rtt: rtt,
			codec: codec,
			camera: facing === 'environment' ? 'Rear Camera' : 'Front Camera',
		});
	} catch (e) {}
}

// ---- Self-heal watchdog -------------------------------------------------
// The phone side mirrors the OBS watchdog: if the peer dies or the camera
// stops delivering frames (stall / black screen / thermal throttling), it
// tears down and restarts the camera+stream automatically so a long recording
// never silently goes dark. A cooldown prevents restart loops.

function torchSupportCheck() {
	const btn = $('btnTorch');
	if (!btn) return;
	let supported = false;
	if (rawStream) {
		const t = rawStream.getVideoTracks()[0];
		const caps = t && t.getCapabilities ? t.getCapabilities() : null;
		supported = caps && Array.isArray(caps.torch) && caps.torch.indexOf(true) !== -1;
	}
	btn.classList.toggle('unsupported', !supported);
	if (!supported && torchOn) {
		torchOn = false;
		btn.classList.remove('active');
	}
}

const CAMERA_STALL_MS = 8000;
const CAMERA_WATCH_GRACE_MS = 10000;

function watchCameraFrames() {
	if (!sourceVideo || typeof sourceVideo.requestVideoFrameCallback !== 'function') return;
	const cb = () => {
		lastCameraFrameAt = performance.now();
		cameraFallbackT = sourceVideo.currentTime;
		try { sourceVideo.requestVideoFrameCallback(cb); } catch (e) {}
	};
	try { sourceVideo.requestVideoFrameCallback(cb); } catch (e) {}
}

function startCameraWatch() {
	cameraWatchStartAt = performance.now();
	lastCameraFrameAt = cameraWatchStartAt;
	cameraFallbackT = sourceVideo ? sourceVideo.currentTime : -1;
	cameraFallbackAt = performance.now();
	watchCameraFrames();
	cameraWatchInt = setInterval(cameraHealth, 2000);
}

function stopCameraWatch() {
	if (cameraWatchInt) {
		clearInterval(cameraWatchInt);
		cameraWatchInt = null;
	}
}

function cameraHealth() {
	if (!started) return;
	// rAF/rVFC/currentTime are throttled when the tab is backgrounded (e.g.
	// screen off), so stall checks would false-trigger; skip while hidden.
	if (document.hidden) return;
	const now = performance.now();
	// Give the camera/canvas a moment to settle before judging it stalled.
	if (now - cameraWatchStartAt < CAMERA_WATCH_GRACE_MS) return;
	if (pc) {
		const conn = pc.connectionState;
		if (conn === 'disconnected' || conn === 'failed' || conn === 'closed') {
			recover('Connection lost — recovering…');
			return;
		}
	}
	if (sourceVideo) {
		// Frame progress is reported via requestVideoFrameCallback when the
		// browser supports it, and always via the video's playback clock. A
		// detached source video may never deliver rVFC callbacks, so the clock
		// is the reliable signal: as long as either one is advancing, the
		// camera is delivering frames.
		const t = sourceVideo.currentTime;
		if (t !== cameraFallbackT) {
			cameraFallbackT = t;
			cameraFallbackAt = now;
		}
		const rvfcFresh = (typeof sourceVideo.requestVideoFrameCallback === 'function') &&
			(now - lastCameraFrameAt < CAMERA_STALL_MS);
		if (!rvfcFresh && now - cameraFallbackAt > CAMERA_STALL_MS) {
			recover('Camera stalled — recovering…');
			return;
		}
	}
	// If the canvas pipeline is active but has stopped rendering, recover so
	// OBS doesn't sit on a black frame.
	if (needsCanvas() && lastRenderAt > 0 && now - lastRenderAt > CAMERA_STALL_MS) {
		recover('Stream stalled — recovering…');
	}
}
let cameraWatchStartAt = 0;
let cameraFallbackT = -1;
let cameraFallbackAt = 0;

async function recover(reason) {
	if (Date.now() - lastRecoverAt < 8000) return;
	lastRecoverAt = Date.now();
	const gen = ++recoverGen;
	setStatus(reason, 'warn');
	await stopCamera();
	setTimeout(() => { if (gen !== recoverGen) return; startCamera(); }, 1200);
}

// ---- Screen wake lock ---------------------------------------------------
// A browser tab is suspended when the screen turns off or the app is pushed
// to the background, which would freeze the WebRTC stream. Keeping a screen
// wake lock while recording holds the screen awake (so the tab keeps running)
// and it is re-acquired automatically when the user returns to the tab.

async function acquireWakeLock() {
	try {
		if (!('wakeLock' in navigator)) return;
		wakeLock = await navigator.wakeLock.request('screen');
		wakeLock.addEventListener('release', () => { wakeLock = null; });
	} catch (e) {}
}

function releaseWakeLock() {
	if (wakeLock) {
		try { wakeLock.release(); } catch (e) {}
		wakeLock = null;
	}
}

document.addEventListener('visibilitychange', () => {
	if (document.visibilityState === 'visible' && started) acquireWakeLock();
});

// ---- Digital zoom -------------------------------------------------------
// WebRTC zoom (track.zoom) applies the phone's optical/digital zoom digitally
// on the encoder side, so zoomed footage is what gets streamed to viewers.
// The capability is per-camera; the controls are dimmed when unsupported.

function zoomSetup() {
	const btnOut = $('btnZoomOut');
	const btnIn = $('btnZoomIn');
	const val = $('zoomVal');
	if (!btnOut || !btnIn || !val) return;
	zoomCaps = null;
	zoomLevel = 1;
	if (rawStream) {
		const t = rawStream.getVideoTracks()[0];
		const caps = t && t.getCapabilities ? t.getCapabilities() : null;
		if (caps && caps.zoom && caps.zoom.max > caps.zoom.min) zoomCaps = caps.zoom;
	}
	const ok = !!zoomCaps;
	btnOut.classList.toggle('unsupported', !ok);
	btnIn.classList.toggle('unsupported', !ok);
	if (val) val.textContent = ok ? '1.0\u00d7' : '\u2014';
}

async function applyZoom(delta) {
	if (!zoomCaps || !rawStream) return;
	const t = rawStream.getVideoTracks()[0];
	let next = zoomLevel + delta;
	next = Math.min(zoomCaps.max, Math.max(zoomCaps.min, next));
	if (Math.abs(next - zoomLevel) < 1e-6) return;
	zoomLevel = next;
	try {
		await t.applyConstraints({ advanced: [{ zoom: zoomLevel }] });
		const applied = t.getSettings().zoom;
		if (applied !== undefined) zoomLevel = applied;
		const val = $('zoomVal');
		if (val) val.textContent = zoomLevel.toFixed(1) + '\u00d7';
	} catch (e) {
		zoomSetup();
	}
}

// ---- Live viewers -------------------------------------------------------
// The server pushes the viewer set every time a viewer joins or leaves, so
// the chip and drawer below are always current.

function updateViewers(count, list) {
	viewerCount = count;
	viewerList = list || [];
	const chip = $('viewerChip');
	if (chip) {
		chip.textContent = count + ' VIEWER' + (count === 1 ? '' : 'S');
		chip.classList.toggle('on', count > 0);
	}
	const el = $('viewerList');
	if (el) {
		el.innerHTML = viewerList.length
			? viewerList.map(v => {
				const name = v.name || 'Viewer';
				const dev = v.device ? v.device : (v.ua ? shortUA(v.ua) : '');
				return `<div class="viewer-item">
					<span class="viewer-name">${escapeHTML(name)}</span>
					<span class="viewer-meta">${escapeHTML(dev)}${v.ip ? ' \u00b7 ' + escapeHTML(v.ip) : ''}</span>
				</div>`;
			}).join('')
			: '<div class="viewer-empty">No viewers yet. Share the view link so others can watch.</div>';
	}
}

function shortUA(ua) {
	if (!ua) return '';
	if (/OBS/i.test(ua)) return 'OBS';
	if (/Chrome/i.test(ua)) return 'Chrome';
	if (/Firefox/i.test(ua)) return 'Firefox';
	if (/Safari/i.test(ua) && !/Chrome/i.test(ua)) return 'Safari';
	if (/Mobile|Android/i.test(ua)) return 'Mobile';
	return 'Browser';
}

function escapeHTML(s) {
	return String(s).replace(/[&<>"']/g, (c) => ({
		'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
	}[c]));
}

function openViewers() {
	$('viewerDrawer').classList.add('open');
	$('viewerBackdrop').classList.add('open');
}
function closeViewers() {
	$('viewerDrawer').classList.remove('open');
	$('viewerBackdrop').classList.remove('open');
}

// ---- Viewer mode --------------------------------------------------------
// Opening the camera link with ?view=1 turns the page into a pure viewer:
// no camera capture, no stream — it just plays the live stream over WebRTC.
// This is how any device on the network can watch in a browser.

const VIEWER_NAME_KEY = 'bubblelorecam_viewer_name';
let viewerPeer = null;
let viewerWS = null;
let viewerName = '';

function viewerWSURL() {
	const camera = params.get('camera') || '1';
	return (location.protocol === 'https:' ? 'wss://' : 'ws://') +
		location.host + '/ws/obs?token=' + encodeURIComponent(token) +
		'&camera=' + encodeURIComponent(camera) +
		'&name=' + encodeURIComponent(viewerName);
}

async function viewerHandleOffer(sdp) {
	if (!viewerPeer) {
		viewerPeer = new RTCPeerConnection({
			iceServers: [{ urls: ['stun:stun.l.google.com:19302', 'stun:stun1.l.google.com:19302'] }],
		});
		viewerPeer.ontrack = (ev) => {
			$('preview').srcObject = ev.streams[0];
			$('preview').play().catch(() => {});
			setStatus('LIVE \u00b7 CAM ' + (params.get('camera') || '1'), 'ok');
		};
		viewerPeer.onicecandidate = (e) => {
			if (e.candidate) viewerSend({ type: 'ice', candidate: e.candidate.toJSON() });
		};
		viewerPeer.onconnectionstatechange = () => {
			const st = viewerPeer.connectionState;
			if (st === 'disconnected' || st === 'failed') setStatus('Disconnected \u2014 reconnecting\u2026', 'warn');
			else if (st === 'connected') setStatus('LIVE \u00b7 CAM ' + (params.get('camera') || '1'), 'ok');
		};
	}
	await viewerPeer.setRemoteDescription({ type: 'offer', sdp });
	const answer = await viewerPeer.createAnswer();
	await viewerPeer.setLocalDescription(answer);
	viewerSend({ type: 'answer', sdp: viewerPeer.localDescription.sdp });
}

function viewerSend(msg) {
	if (viewerWS && viewerWS.readyState === WebSocket.OPEN) viewerWS.send(JSON.stringify(msg));
}

function viewerTeardown() {
	if (viewerPeer) { try { viewerPeer.close(); } catch (e) {} viewerPeer = null; }
	$('preview').srcObject = null;
}

function viewerConnect() {
	viewerWS = new WebSocket(viewerWSURL());
	viewerWS.onopen = () => setStatus('Connecting\u2026', '');
	viewerWS.onmessage = async (ev) => {
		const msg = JSON.parse(ev.data);
		if (msg.type === 'offer') {
			await viewerHandleOffer(msg.sdp);
		} else if (msg.type === 'ice' && msg.candidate) {
			if (viewerPeer) await viewerPeer.addIceCandidate(msg.candidate);
		} else if (msg.type === 'waiting') {
			viewerTeardown();
			setStatus('Waiting for phone\u2026', 'warn');
		} else if (msg.type === 'error') {
			setStatus(msg.message || 'Connection Error', 'err');
		}
	};
	viewerWS.onclose = () => {
		viewerTeardown();
		setStatus('Disconnected \u2014 reconnecting\u2026', 'warn');
		setTimeout(() => viewerConnect(), 2000);
	};
	viewerWS.onerror = () => setStatus('Connection Error', 'err');
}

function initViewer() {
	document.body.classList.add('view-mode');
	viewerName = params.get('name') || '';
	if (!viewerName) {
		try { viewerName = localStorage.getItem(VIEWER_NAME_KEY) || ''; } catch (e) {}
	}
	if (!viewerName) {
		viewerName = window.prompt('Name this viewer (shown to the camera owner):') || '';
		if (viewerName) {
			try { localStorage.setItem(VIEWER_NAME_KEY, viewerName); } catch (e) {}
		}
	}
	if (!viewerName) viewerName = 'Viewer';
	const el = $('viewerChip');
	if (el) el.style.display = 'none';
	syncFullscreen();
	pokeUI();
	viewerConnect();
}

// ---- Controls ------------------------------------------------------------

function bindRange(id, valId, key) {
	const el = $(id);
	const out = $(valId);
	el.addEventListener('input', () => {
		effects[key] = parseInt(el.value, 10);
		out.textContent = el.value;
		applyPipeline();
	});
}

function bindColor(id, valId, key) {
	const el = $(id);
	const out = $(valId);
	el.addEventListener('input', () => {
		effects[key] = el.value;
		out.textContent = el.value.toUpperCase();
		applyPipeline();
	});
}

bindRange('bright', 'brightVal', 'brightness');
bindRange('contrast', 'contrastVal', 'contrast');
bindRange('saturation', 'saturationVal', 'saturation');
bindRange('hue', 'hueVal', 'hue');
bindRange('keyTol', 'keyTolVal', 'tolerance');
bindColor('keyColor', 'keyColorVal', 'keyColor');
bindColor('bgColor', 'bgColorVal', 'bgColor');

$('effPreset').addEventListener('change', () => { effects.preset = $('effPreset').value; applyPipeline(); });
$('rotateSel').addEventListener('change', () => { effects.rotate = parseInt($('rotateSel').value, 10); applyPipeline(); });
$('mirror').addEventListener('change', () => { effects.mirror = $('mirror').checked; applyPipeline(); });
$('flip').addEventListener('change', () => { effects.flip = $('flip').checked; applyPipeline(); });
$('bgMode').addEventListener('change', () => { effects.background = $('bgMode').value; applyPipeline(); });

const timerObsEl = $('timerObs');
if (timerObsEl) {
	timerObsEl.checked = timerInObs;
	timerObsEl.addEventListener('change', () => {
		timerInObs = timerObsEl.checked;
		try { localStorage.setItem(TIMER_KEY, timerInObs ? '1' : '0'); } catch (e) {}
		syncTimerOverlay();
		if (started) applyPipeline();
	});
}

// ---- Torch / fullscreen / auto-hiding UI --------------------------------

let torchOn = false;
async function toggleTorch() {
	if (!rawStream) {
		setStatus('Start the camera first', 'warn');
		return;
	}
	const t = rawStream.getVideoTracks()[0];
	if (!t) return;
	try {
		// advanced constraints are best-effort and resolve silently even when
		// unsupported, so check capability up front and verify afterwards.
		const caps = t.getCapabilities ? t.getCapabilities() : null;
		const supported = caps && Array.isArray(caps.torch) && caps.torch.indexOf(true) !== -1;
		if (!supported) {
			setStatus('Flashlight not supported on this camera', 'err');
			$('btnTorch').classList.remove('active');
			return;
		}
		torchOn = !torchOn;
		await t.applyConstraints({ advanced: [{ torch: torchOn }] });
		const applied = t.getSettings().torch;
		if (applied !== undefined && applied !== torchOn) {
			torchOn = !torchOn;
			$('btnTorch').classList.remove('active');
			setStatus('Flashlight failed to turn on', 'err');
			return;
		}
		$('btnTorch').classList.toggle('active', torchOn);
		setStatus(torchOn ? 'Flashlight ON' : 'Flashlight OFF', '');
	} catch (e) {
		torchOn = false;
		$('btnTorch').classList.remove('active');
		setStatus('Flashlight not available', 'err');
	}
}

async function toggleFullscreen() {
	try {
		if (document.fullscreenElement) {
			await document.exitFullscreen();
		} else {
			await document.documentElement.requestFullscreen();
		}
	} catch (e) {}
}

function syncFullscreen() {
	const fs = !!document.fullscreenElement;
	$('btnFs').classList.toggle('active', fs);
	$('iconExpand').style.display = fs ? 'none' : 'block';
	$('iconCompress').style.display = fs ? 'block' : 'none';
}

const UI_IDLE_MS = 120000;
let uiTimer = null;
function pokeUI() {
	const ov = document.querySelector('.cam-overlay');
	if (!ov) return;
	ov.classList.remove('ui-hidden');
	clearTimeout(uiTimer);
	uiTimer = setTimeout(() => ov.classList.add('ui-hidden'), UI_IDLE_MS);
}

$('btnStart').addEventListener('click', () => {
	recoverGen++; // cancel any pending auto-recovery on manual action
	if (started) {
		stopCamera();
	} else {
		startCamera();
	}
});
$('btnSwitch').addEventListener('click', switchCamera);
$('btnRotate').addEventListener('click', rotateOrientation);
$('btnTorch').addEventListener('click', toggleTorch);
$('btnFs').addEventListener('click', toggleFullscreen);
document.addEventListener('fullscreenchange', syncFullscreen);
document.addEventListener('pointerdown', pokeUI, { passive: true });
$('btnSettings').addEventListener('click', () => $('settingsPanel').classList.add('open'));
$('btnCloseSettings').addEventListener('click', () => $('settingsPanel').classList.remove('open'));
$('resolution').addEventListener('change', () => { if (started) swapSource(); });
$('fps').addEventListener('change', () => { if (started) swapSource(); });

$('viewerChip').addEventListener('click', () => { if (viewerCount > 0) openViewers(); });
$('btnCloseViewers').addEventListener('click', closeViewers);
$('viewerBackdrop').addEventListener('click', closeViewers);
$('btnZoomOut').addEventListener('click', () => applyZoom(-1));
$('btnZoomIn').addEventListener('click', () => applyZoom(1));

if (viewMode) {
	initViewer();
} else {
	pokeUI();
	connectWS();
}