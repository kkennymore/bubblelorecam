package server

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lan-camera-bridge/internal/webrtc"
)

var connSeq int64

func (s *Server) handleCameraWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Warn("camera ws upgrade failed", "error", err)
		return
	}
	id := fmt.Sprintf("cam%d", atomic.AddInt64(&connSeq, 1))
	device := r.URL.Query().Get("device")

	var index int
	if idx, ok := s.tokenIndex(r.URL.Query().Get("token")); ok {
		// Connected with a camera-specific token: this phone IS that camera.
		index = s.bridge.ClaimIndex(id, idx)
		if device != "" {
			s.devices.touch(device, index, "")
		}
	} else if s.urlStatic() {
		// A known device reuses its camera index so its OBS URL stays stable
		// until the device is forgotten. A reconnect evicts any stale session
		// still holding the slot (e.g. a previous duplicate socket), so the
		// phone always lands on the same camera instead of leaking a new one.
		index = s.devices.indexFor(device)
		if index == 0 {
			index = s.devices.allocateIndex()
		}
		index = s.bridge.ClaimIndex(id, index)
		if device != "" {
			s.devices.touch(device, index, "")
		}
	} else {
		// Dynamic mode: every connection gets a fresh camera index.
		index = s.bridge.ClaimIndex(id, 0)
		if device != "" {
			s.devices.markSeen(device)
		}
	}
	_ = s.cameraToken(index)
	s.bridge.SetCameraCloseWS(id, func() { _ = conn.Close() })
	s.logger.Info("camera connected", "id", id, "index", index, "device", device)

	send := func(data []byte) error {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, data)
	}

	// Tell the phone which camera slot it occupies.
	_ = s.bridge.SendTo(send, webrtc.SignalMessage{Type: webrtc.MsgReady, Index: index})
	// Give the phone the current viewer set straight away (it also gets live
	// updates whenever a viewer joins or leaves).
	count, list := s.bridge.Viewers(index)
	_ = s.bridge.SendTo(send, webrtc.SignalMessage{Type: webrtc.MsgViewers, ViewerCount: count, Viewers: list})

	defer func() {
		s.bridge.CameraDisconnected(id)
		if device != "" {
			if s.urlStatic() {
				s.devices.touch(device, index, "")
			} else {
				s.devices.markSeen(device)
			}
		}
		_ = conn.Close()
		s.logger.Info("camera disconnected", "id", id, "device", device)
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg webrtc.SignalMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Type == webrtc.MsgStats {
			s.devices.setName(device, msg.Camera)
		}
		if err := s.bridge.CameraMessage(id, msg, send); err != nil {
			s.logger.Warn("camera signaling error", "id", id, "error", err)
			_ = s.bridge.SendError(send, err.Error())
		}
	}
}

func (s *Server) handleObsWS(w http.ResponseWriter, r *http.Request) {
	index, err := strconv.Atoi(r.URL.Query().Get("camera"))
	if err != nil || index < 1 {
		index = 1
	}
	// A camera-specific token is only valid for its own camera.
	if idx, ok := s.tokenIndex(r.URL.Query().Get("token")); ok && idx != index {
		http.Error(w, "token does not match camera", http.StatusForbidden)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Warn("obs ws upgrade failed", "error", err)
		return
	}
	id := fmt.Sprintf("obs%d", atomic.AddInt64(&connSeq, 1))
	name := r.URL.Query().Get("name")
	device := r.URL.Query().Get("device")
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	s.logger.Info("obs client connected", "id", id, "camera", index, "name", name, "ip", host)

	send := func(data []byte) error {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return conn.WriteMessage(websocket.TextMessage, data)
	}

	if err := s.bridge.ObsConnect(index, id, name, device, r.UserAgent(), host, send); err != nil {
		s.logger.Warn("obs connect error", "id", id, "error", err)
		_ = s.bridge.SendError(send, err.Error())
		_ = conn.Close()
		return
	}

	defer func() {
		s.bridge.ObsDisconnect(index, id)
		_ = conn.Close()
		s.logger.Info("obs client disconnected", "id", id)
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg webrtc.SignalMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if err := s.bridge.ObsMessage(index, id, msg); err != nil {
			s.logger.Warn("obs signaling error", "id", id, "error", err)
		}
	}
}
