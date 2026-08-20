package webrtc

import (
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(discardWriter{}, nil))
}

func TestNewBridge(t *testing.T) {
	b, err := NewBridge(testLogger())
	if err != nil {
		t.Fatal(err)
	}
	if b == nil {
		t.Fatal("nil bridge")
	}
	b.Shutdown()
}

func TestBridgeInitialState(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	if len(b.Cameras()) != 0 {
		t.Error("expected no cameras initially")
	}
}

func TestCameraIndicesAreMonotonic(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	i1 := b.NewCamera("cam1", 0)
	i2 := b.NewCamera("cam2", 0)
	i3 := b.NewCamera("cam3", 0)
	if !(i1 < i2 && i2 < i3) {
		t.Fatalf("indices not monotonic: %d, %d, %d", i1, i2, i3)
	}
	if idx := b.CameraIndex("cam2"); idx != i2 {
		t.Fatalf("CameraIndex(cam2) = %d, want %d", idx, i2)
	}
}

func TestNewCameraHonorsRequestedIndex(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	if idx := b.NewCamera("cam1", 5); idx != 5 {
		t.Fatalf("wanted index 5, got %d", idx)
	}
	if idx := b.NewCamera("cam2", 5); idx == 5 {
		t.Fatalf("index 5 is taken, should have been reassigned")
	}
}

func TestClaimIndexEvictsStaleSession(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	if idx := b.NewCamera("cam1", 5); idx != 5 {
		t.Fatalf("wanted index 5, got %d", idx)
	}
	// A reconnect from the same camera must reclaim its slot, not leak a new
	// index (this was the "multiple cams" symptom).
	if idx := b.ClaimIndex("cam2", 5); idx != 5 {
		t.Fatalf("ClaimIndex should have evicted cam1 and claimed 5, got %d", idx)
	}
	if b.CameraExists("cam1") {
		t.Error("stale session cam1 should have been evicted")
	}
	if idx := b.CameraIndex("cam2"); idx != 5 {
		t.Errorf("cam2 index = %d, want 5", idx)
	}
}

func TestClaimIndexEvictionClosesOldSocket(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	closed := make(chan struct{}, 1)
	b.NewCamera("cam1", 5)
	b.SetCameraCloseWS("cam1", func() { closed <- struct{}{} })
	b.ClaimIndex("cam2", 5)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("evicted camera's closeWS was not called")
	}
}

func TestCameraPeerEndedKeepsSession(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	idx := b.NewCamera("cam1", 0)
	b.CameraPeerEnded("cam1")
	// The session must survive a peer teardown so the phone can re-offer on its
	// still-open signaling socket (self-heal / stop + restart).
	if !b.CameraExists("cam1") {
		t.Fatal("session should remain after CameraPeerEnded")
	}
	if b.CameraIndex("cam1") != idx {
		t.Errorf("cam1 index changed from %d to %d after peer ended", idx, b.CameraIndex("cam1"))
	}
	// Full teardown still removes the session.
	b.CameraDisconnected("cam1")
	if b.CameraExists("cam1") {
		t.Error("session should be gone after CameraDisconnected")
	}
}

func TestCameraDisconnectReusesIndex(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	i1 := b.NewCamera("cam1", 0)
	b.NewCamera("cam2", 0)
	b.CameraDisconnected("cam1")
	b.CameraDisconnected("cam2")
	i3 := b.NewCamera("cam3", 0)
	if i3 != i1+2 {
		t.Fatalf("expected monotonic index, got %d", i3)
	}
}

func TestObsConnectWaitsForCamera(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()

	var sent []SignalMessage
	send := func(data []byte) error {
		var msg SignalMessage
		_ = json.Unmarshal(data, &msg)
		sent = append(sent, msg)
		return nil
	}
	idx := b.NewCamera("cam1", 0)
	if err := b.ObsConnect(idx, "obs1", "Test", "", "", "192.168.1.5", send); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].Type != MsgWaiting {
		t.Fatalf("expected waiting message, got %+v", sent)
	}
}

func TestCameraMessageStats(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()

	idx := b.NewCamera("cam1", 0)
	msg := SignalMessage{
		Type:    MsgStats,
		Width:   1280,
		Height:  720,
		FPS:     30,
		Bitrate: 2400,
		RTT:     45,
		Camera:  "Rear Camera",
		Codec:   "VP8",
	}
	if err := b.CameraMessage("cam1", msg, nil); err != nil {
		t.Fatal(err)
	}
	cams := b.Cameras()
	if len(cams) != 1 {
		t.Fatalf("expected 1 camera, got %d", len(cams))
	}
	st := cams[0].Stats
	if st.Resolution != "1280x720" {
		t.Errorf("Resolution = %q", st.Resolution)
	}
	if st.FPS != 30 {
		t.Errorf("FPS = %v", st.FPS)
	}
	if st.BitrateKbps != 2400 {
		t.Errorf("BitrateKbps = %v", st.BitrateKbps)
	}
	if st.Codec != "VP8" {
		t.Errorf("Codec = %q", st.Codec)
	}
	if cams[0].Index != idx {
		t.Errorf("Index = %d, want %d", cams[0].Index, idx)
	}
}

func TestCameraMessageUnknownSession(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	if err := b.CameraMessage("nope", SignalMessage{Type: MsgStats}, nil); err == nil {
		t.Fatal("expected error for unknown camera session")
	}
}

func TestCameraDisconnectIdempotent(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	b.CameraDisconnected("cam1")
	b.CameraDisconnected("cam1")
}

func TestObsDisconnectUnknown(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	b.ObsDisconnect(1, "does-not-exist")
}

func TestSendError(t *testing.T) {
	b, _ := NewBridge(testLogger())
	defer b.Shutdown()
	var got SignalMessage
	send := func(data []byte) error {
		_ = json.Unmarshal(data, &got)
		return nil
	}
	if err := b.SendError(send, "boom"); err != nil {
		t.Fatal(err)
	}
	if got.Type != MsgError || got.Message != "boom" {
		t.Errorf("unexpected error message %+v", got)
	}
}
