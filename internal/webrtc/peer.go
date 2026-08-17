package webrtc

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// obsQueueSize bounds the per-OBS outbound queue. LAN delivery is essentially
// instantaneous, so the queue is normally empty; it only exists to decouple a
// slow OBS peer from the phone feed. When full, the oldest packet is dropped
// (kept live/latest) so latency never accumulates.
const obsQueueSize = 30

// iceServers includes a public STUN server so phones/viewers behind a NAT'd
// Wi-Fi extender or router can still discover a reachable path to the computer.
// On a plain flat LAN host candidates already suffice; the STUN server is
// simply skipped when offline.
var iceServers = []webrtc.ICEServer{
	{URLs: []string{"stun:stun.l.google.com:19302", "stun:stun1.l.google.com:19302"}},
}

type Stats struct {
	Connected   bool    `json:"connected"`
	Codec       string  `json:"codec"`
	Resolution  string  `json:"resolution"`
	FPS         float64 `json:"fps"`
	BitrateKbps float64 `json:"bitrate_kbps"`
	PacketLoss  float64 `json:"packet_loss"`
	LatencyMs   float64 `json:"latency_ms"`
	Camera      string  `json:"camera"`
	Packets     uint64  `json:"packets"`
}

// ViewerInfo identifies one attached viewer (OBS browser source or a browser
// on any device on the LAN) so the phone can show who is watching.
type ViewerInfo struct {
	Name   string `json:"name"`
	Device string `json:"device,omitempty"`
	UA     string `json:"ua,omitempty"`
	IP     string `json:"ip,omitempty"`
}

type SignalMessage struct {
	Type        string                   `json:"type"`
	SDP         string                   `json:"sdp,omitempty"`
	Candidate   *webrtc.ICECandidateInit `json:"candidate,omitempty"`
	Message     string                   `json:"message,omitempty"`
	Index       int                      `json:"index,omitempty"`
	Width       int                      `json:"width,omitempty"`
	Height      int                      `json:"height,omitempty"`
	FPS         float64                  `json:"fps,omitempty"`
	Bitrate     float64                  `json:"bitrate,omitempty"`
	RTT         float64                  `json:"rtt,omitempty"`
	Camera      string                   `json:"camera,omitempty"`
	Codec       string                   `json:"codec,omitempty"`
	ViewerCount int                      `json:"viewer_count,omitempty"`
	Viewers     []ViewerInfo             `json:"viewers,omitempty"`
}

const (
	MsgOffer   = "offer"
	MsgAnswer  = "answer"
	MsgICE     = "ice"
	MsgStats   = "stats"
	MsgWaiting = "waiting"
	MsgError   = "error"
	MsgStop    = "stop"
	MsgReady   = "ready"
	MsgViewers = "viewers"
)

type CameraStatus struct {
	ID        string `json:"id"`
	Index     int    `json:"index"`
	Connected bool   `json:"connected"`
	Stats     Stats  `json:"stats"`
	Viewers   int    `json:"viewers"`
}

type obsLink struct {
	id        string
	name      string
	device    string
	ua        string
	ip        string
	pc        *webrtc.PeerConnection
	track     *webrtc.TrackLocalStaticRTP
	send      func([]byte) error
	in        chan *rtp.Packet
	stop      chan struct{}
	closeOnce sync.Once
}

func (l *obsLink) stopWriter() {
	l.closeOnce.Do(func() { close(l.stop) })
}

type obsWait struct {
	id     string
	name   string
	device string
	ua     string
	ip     string
	send   func([]byte) error
}

// camera represents one connected phone and its OBS fan-out peers.
type camera struct {
	id        string
	index     int
	pc        *webrtc.PeerConnection
	track     *webrtc.TrackRemote
	obs       map[string]*obsLink
	seq       int
	stats     Stats
	phoneSend func([]byte) error
}

// Bridge manages any number of phone (receiver) peers and relays each phone's
// RTP stream to its own set of OBS (sender) peers without transcoding.
type Bridge struct {
	mu        sync.Mutex
	logger    *slog.Logger
	api       *webrtc.API
	cameras   map[string]*camera
	indexObs  map[int][]obsWait
	nextIndex int
	onState   func()
}

func NewBridge(logger *slog.Logger) (*Bridge, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	i := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, i); err != nil {
		return nil, err
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(i))
	return &Bridge{
		logger:   logger,
		api:      api,
		cameras:  make(map[string]*camera),
		indexObs: make(map[int][]obsWait),
	}, nil
}

func (b *Bridge) SetOnPhoneStateChange(fn func()) { b.onState = fn }

func (b *Bridge) notify() {
	if b.onState != nil {
		b.onState()
	}
}

func (b *Bridge) sendTo(send func([]byte) error, msg SignalMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if send != nil {
		return send(data)
	}
	return nil
}

// SendTo marshals and sends a signal message to a connected peer.
func (b *Bridge) SendTo(send func([]byte) error, msg SignalMessage) error {
	return b.sendTo(send, msg)
}

// SendError sends an error message to a connected peer.
func (b *Bridge) SendError(send func([]byte) error, msg string) error {
	return b.sendTo(send, SignalMessage{Type: MsgError, Message: msg})
}

// NewCamera registers a new camera session. If index is positive it claims
// that slot (so a returning device keeps its OBS URL); otherwise the next free
// index is assigned. It returns the index the session actually got.
func (b *Bridge) NewCamera(id string, index int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if index <= 0 || b.indexTaken(index) {
		index = b.nextFreeIndex()
	}
	c := &camera{id: id, index: index, obs: make(map[string]*obsLink)}
	b.cameras[id] = c
	return c.index
}

func (b *Bridge) indexTaken(index int) bool {
	for _, c := range b.cameras {
		if c.index == index {
			return true
		}
	}
	return false
}

func (b *Bridge) nextFreeIndex() int {
	for {
		b.nextIndex++
		if !b.indexTaken(b.nextIndex) {
			return b.nextIndex
		}
	}
}

// CameraIndex returns the 1-based index of a camera session.
func (b *Bridge) CameraIndex(id string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.cameras[id]; ok {
		return c.index
	}
	return 0
}

func (b *Bridge) CameraExists(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.cameras[id]
	return ok
}

// Cameras returns a snapshot of all camera sessions sorted by index.
func (b *Bridge) Cameras() []CameraStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]CameraStatus, 0, len(b.cameras))
	for _, c := range b.cameras {
		out = append(out, CameraStatus{ID: c.id, Index: c.index, Connected: c.track != nil, Stats: c.stats, Viewers: len(c.obs)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// SetupCameraPeer creates (or replaces) the peer connection for a camera.
func (b *Bridge) SetupCameraPeer(id string, send func([]byte) error) (*webrtc.PeerConnection, error) {
	b.mu.Lock()
	c := b.cameras[id]
	if c == nil {
		b.mu.Unlock()
		return nil, errors.New("camera session not found")
	}
	b.teardownCameraLocked(c)
	pc, err := b.api.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers})
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	c.pc = pc
	c.phoneSend = send
	b.mu.Unlock()

	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		b.mu.Lock()
		c.track = track
		c.stats.Codec = track.Codec().MimeType
		c.stats.Connected = true
		b.mu.Unlock()
		b.logger.Info("camera track attached", "camera", id, "index", c.index, "codec", track.Codec().MimeType)
		go b.relayLoop(c, track)
		b.pushToObsPeers(c.index)
		b.pushViewers(c)
		b.notify()
	})

	pc.OnICECandidate(func(ice *webrtc.ICECandidate) {
		if ice == nil {
			return
		}
		init := ice.ToJSON()
		_ = b.sendTo(send, SignalMessage{Type: MsgICE, Candidate: &init})
	})

	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		b.logger.Info("phone peer state changed", "camera", id, "state", s.String())
		if s == webrtc.PeerConnectionStateFailed || s == webrtc.PeerConnectionStateClosed {
			b.CameraDisconnected(id)
		}
	})
	return pc, nil
}

// CameraMessage handles phone signaling messages for one camera.
func (b *Bridge) CameraMessage(id string, msg SignalMessage, send func([]byte) error) error {
	b.mu.Lock()
	c, ok := b.cameras[id]
	b.mu.Unlock()
	if !ok {
		return errors.New("camera session not found")
	}

	switch msg.Type {
	case MsgOffer:
		var pc *webrtc.PeerConnection
		b.mu.Lock()
		pc = c.pc
		b.mu.Unlock()
		if pc == nil {
			var err error
			pc, err = b.SetupCameraPeer(id, send)
			if err != nil {
				return err
			}
		}
		if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: msg.SDP}); err != nil {
			return err
		}
		answer, err := pc.CreateAnswer(nil)
		if err != nil {
			return err
		}
		if err := pc.SetLocalDescription(answer); err != nil {
			return err
		}
		return b.sendTo(send, SignalMessage{Type: MsgAnswer, SDP: answer.SDP})
	case MsgICE:
		b.mu.Lock()
		pc := c.pc
		b.mu.Unlock()
		if pc == nil {
			return errors.New("no camera peer")
		}
		if msg.Candidate != nil {
			return pc.AddICECandidate(*msg.Candidate)
		}
	case MsgStop:
		b.CameraDisconnected(id)
	case MsgStats:
		b.mu.Lock()
		if msg.Width > 0 && msg.Height > 0 {
			c.stats.Resolution = fmt.Sprintf("%dx%d", msg.Width, msg.Height)
		}
		if msg.FPS > 0 {
			c.stats.FPS = msg.FPS
		}
		if msg.Bitrate > 0 {
			c.stats.BitrateKbps = msg.Bitrate
		}
		if msg.RTT >= 0 && msg.RTT < 30000 {
			c.stats.LatencyMs = msg.RTT
		}
		if msg.Camera != "" {
			c.stats.Camera = msg.Camera
		}
		if msg.Codec != "" {
			c.stats.Codec = msg.Codec
		}
		b.mu.Unlock()
	}
	return nil
}

// CameraDisconnected removes a camera session and parks its OBS clients so
// they resume when a new phone claims the same camera index.
func (b *Bridge) CameraDisconnected(id string) {
	b.mu.Lock()
	c, ok := b.cameras[id]
	if !ok {
		b.mu.Unlock()
		return
	}
	b.teardownCameraLocked(c)
	delete(b.cameras, id)
	b.mu.Unlock()
	b.logger.Info("camera disconnected", "camera", id, "index", c.index)
	b.notify()
}

func (b *Bridge) teardownCameraLocked(c *camera) {
	if c.pc != nil {
		_ = c.pc.Close()
	}
	c.pc = nil
	c.track = nil
	c.stats = Stats{}
	for oid, link := range c.obs {
		delete(c.obs, oid)
		link.stopWriter()
		if link.pc != nil {
			_ = link.pc.Close()
		}
		if link.send != nil {
			b.indexObs[c.index] = append(b.indexObs[c.index], obsWait{id: link.id, name: link.name, device: link.device, ua: link.ua, ip: link.ip, send: link.send})
		}
	}
	for i := range b.indexObs[c.index] {
		_ = b.sendTo(b.indexObs[c.index][i].send, SignalMessage{Type: MsgWaiting, Message: "Waiting for phone..."})
	}
}

// relayLoop reads RTP from one phone track, fans it out to that camera's OBS
// peers and computes receive-side statistics.
func (b *Bridge) relayLoop(c *camera, track *webrtc.TrackRemote) {
	var lastSeq uint16
	var hasSeq bool
	var lastTs uint32
	var frames, total, missing, bytesSec uint64
	var start time.Time
	var lastPLI time.Time

	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			break
		}
		b.mu.Lock()
		// Non-blocking fan-out: each OBS peer drains its own queue on a writer
		// goroutine, so a slow consumer never blocks this loop or other cameras.
		hasObs := len(c.obs) > 0
		for _, link := range c.obs {
			enqueueLink(link, pkt)
		}
		total++
		if !hasSeq {
			hasSeq = true
		} else {
			diff := int(pkt.SequenceNumber) - int(lastSeq)
			if diff < 0 {
				diff += 65536
			}
			if diff > 1 && diff < 30000 {
				missing += uint64(diff - 1)
			}
		}
		lastSeq = pkt.SequenceNumber
		if pkt.Timestamp != lastTs {
			lastTs = pkt.Timestamp
			frames++
		}
		bytesSec += uint64(len(pkt.Payload) + 12)
		now := time.Now()
		if start.IsZero() {
			start = now
		}
		if now.Sub(start) >= time.Second {
			secs := now.Sub(start).Seconds()
			c.stats.FPS = float64(frames) / secs
			c.stats.BitrateKbps = float64(bytesSec) * 8 / secs / 1000
			c.stats.PacketLoss = float64(missing) / float64(total) * 100
			c.stats.Packets = total
			frames, bytesSec = 0, 0
			start = now
		}
		b.mu.Unlock()

		// Periodic keyframe: any packet hiccup can desync an OBS decoder, and a
		// desynced decoder waits for a keyframe that only the phone can produce.
		// A bounded GOP (~2s) means OBS self-recovers in at most 2s instead of
		// freezing until its Browser Source is manually refreshed. Runs only
		// while at least one OBS peer is attached to this camera.
		if hasObs && time.Since(lastPLI) >= 2*time.Second {
			lastPLI = time.Now()
			b.requestKeyframe(c)
		}
	}
	b.logger.Info("phone track ended", "camera", c.id)
	b.CameraDisconnected(c.id)
}

// ObsConnect registers an OBS client for a camera index. If that camera is
// streaming it immediately creates a peer and sends an offer; otherwise the
// client waits until a phone claims the index. name/device/ua/ip identify the
// viewer to the phone's live viewer list.
func (b *Bridge) ObsConnect(index int, obsID, name, device, ua, ip string, send func([]byte) error) error {
	b.mu.Lock()
	var c *camera
	for _, cam := range b.cameras {
		if cam.index == index {
			c = cam
			break
		}
	}
	if c == nil || c.track == nil {
		b.indexObs[index] = append(b.indexObs[index], obsWait{id: obsID, name: name, device: device, ua: ua, ip: ip, send: send})
		b.mu.Unlock()
		return b.sendTo(send, SignalMessage{Type: MsgWaiting, Message: "Waiting for phone..."})
	}
	pc, err := b.createObsPeerLocked(c, obsID, name, device, ua, ip, send)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	b.requestKeyframe(c)
	b.pushViewers(c)
	return b.offerObsPeer(pc, send)
}

func (b *Bridge) createObsPeerLocked(c *camera, obsID, name, device, ua, ip string, send func([]byte) error) (*webrtc.PeerConnection, error) {
	pc, err := b.api.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers})
	if err != nil {
		return nil, err
	}
	codec := c.track.Codec()
	c.seq++
	trackLocal, err := webrtc.NewTrackLocalStaticRTP(codec.RTPCodecCapability, fmt.Sprintf("cam%d-obs%d", c.index, c.seq), fmt.Sprintf("cam%d-obs%d", c.index, c.seq))
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	if _, err := pc.AddTrack(trackLocal); err != nil {
		_ = pc.Close()
		return nil, err
	}
	link := &obsLink{
		id:     obsID,
		name:   name,
		device: device,
		ua:     ua,
		ip:     ip,
		pc:     pc,
		track:  trackLocal,
		send:   send,
		in:     make(chan *rtp.Packet, obsQueueSize),
		stop:   make(chan struct{}),
	}
	c.obs[obsID] = link
	b.startObsWriter(link)
	pc.OnICECandidate(func(ice *webrtc.ICECandidate) {
		if ice == nil {
			return
		}
		init := ice.ToJSON()
		_ = b.sendTo(send, SignalMessage{Type: MsgICE, Candidate: &init})
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateClosed || s == webrtc.PeerConnectionStateFailed {
			b.ObsDisconnect(c.index, obsID)
		} else if s == webrtc.PeerConnectionStateConnected {
			// Ask the phone for a fresh keyframe so video appears immediately.
			b.requestKeyframe(c)
		}
	})
	return pc, nil
}

// startObsWriter consumes the link's outbound queue on its own goroutine so a
// slow or stalled OBS peer can never block the phone relay.
func (b *Bridge) startObsWriter(link *obsLink) {
	go func() {
		for {
			select {
			case <-link.stop:
				return
			case pkt, ok := <-link.in:
				if !ok {
					return
				}
				if err := link.track.WriteRTP(pkt); err != nil {
					b.logger.Warn("obs write failed, closing peer", "obs", link.id, "error", err)
					_ = link.pc.Close() // state change triggers ObsDisconnect
					return
				}
			}
		}
	}()
}

// enqueueLink hands a packet to an OBS link without ever blocking. If the
// queue is full the oldest packet is dropped first so the freshest frame
// always wins (live video: never accumulate latency).
func enqueueLink(link *obsLink, pkt *rtp.Packet) {
	select {
	case link.in <- pkt:
		return
	default:
	}
	select {
	case <-link.in:
	default:
	}
	select {
	case link.in <- pkt:
	default:
	}
}

// requestKeyframe sends RTCP PLI to the phone so its encoder emits an
// immediate keyframe (otherwise OBS would wait for the next periodic one).
func (b *Bridge) requestKeyframe(c *camera) {
	if c == nil || c.pc == nil || c.track == nil {
		return
	}
	ssrc := c.track.SSRC()
	if ssrc == 0 {
		return
	}
	_ = c.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(ssrc)}})
}

func (b *Bridge) offerObsPeer(pc *webrtc.PeerConnection, send func([]byte) error) error {
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		_ = pc.Close()
		return err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		_ = pc.Close()
		return err
	}
	return b.sendTo(send, SignalMessage{Type: MsgOffer, SDP: offer.SDP})
}

// pushToObsPeers sends offers to OBS clients waiting on a camera index.
func (b *Bridge) pushToObsPeers(index int) {
	b.mu.Lock()
	waits := b.indexObs[index]
	delete(b.indexObs, index)
	b.mu.Unlock()
	for _, w := range waits {
		_ = b.ObsConnect(index, w.id, w.name, w.device, w.ua, w.ip, w.send)
	}
}

// ObsMessage handles OBS answer/ice messages.
func (b *Bridge) ObsMessage(index int, obsID string, msg SignalMessage) error {
	b.mu.Lock()
	var link *obsLink
	for _, c := range b.cameras {
		if c.index == index {
			if l, ok := c.obs[obsID]; ok {
				link = l
			}
			break
		}
	}
	b.mu.Unlock()
	if link == nil {
		return errors.New("unknown obs peer")
	}
	switch msg.Type {
	case MsgAnswer:
		if msg.SDP != "" {
			return link.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: msg.SDP})
		}
	case MsgICE:
		if msg.Candidate != nil {
			return link.pc.AddICECandidate(*msg.Candidate)
		}
	}
	return nil
}

func (b *Bridge) ObsDisconnect(index int, obsID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cameras {
		if c.index == index {
			if link, ok := c.obs[obsID]; ok {
				delete(c.obs, obsID)
				link.stopWriter()
				if link.pc != nil {
					_ = link.pc.Close()
				}
				b.pushViewers(c)
				return
			}
			break
		}
	}
	waits := b.indexObs[index]
	for i, w := range waits {
		if w.id == obsID {
			b.indexObs[index] = append(waits[:i], waits[i+1:]...)
			return
		}
	}
}

// Viewers returns the live viewer count and identity list for a camera index.
func (b *Bridge) Viewers(index int) (int, []ViewerInfo) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cameras {
		if c.index == index {
			out := make([]ViewerInfo, 0, len(c.obs))
			for _, l := range c.obs {
				out = append(out, ViewerInfo{Name: l.name, Device: l.device, UA: l.ua, IP: l.ip})
			}
			return len(out), out
		}
	}
	return 0, nil
}

// pushViewers broadcasts the current viewer set to the camera's phone so the
// phone can show who is watching in real time.
func (b *Bridge) pushViewers(c *camera) {
	if c == nil || c.phoneSend == nil {
		return
	}
	list := make([]ViewerInfo, 0, len(c.obs))
	for _, l := range c.obs {
		list = append(list, ViewerInfo{Name: l.name, Device: l.device, UA: l.ua, IP: l.ip})
	}
	_ = b.sendTo(c.phoneSend, SignalMessage{Type: MsgViewers, ViewerCount: len(list), Viewers: list})
}

func (b *Bridge) Shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cameras {
		b.teardownCameraLocked(c)
	}
	b.cameras = make(map[string]*camera)
	b.indexObs = make(map[int][]obsWait)
}
