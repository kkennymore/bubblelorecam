package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DeviceEntry is a persistent record of a known phone. A device is identified
// by an ID stored on the phone (localStorage) and sent with every connection,
// so a returning phone reuses the same camera index and OBS URL.
type DeviceEntry struct {
	ID       string `json:"id"`
	Index    int    `json:"index"`
	Name     string `json:"name"`
	LastSeen int64  `json:"last_seen"` // unix seconds
}

type deviceRegistry struct {
	mu      sync.Mutex
	path    string
	devices map[string]*DeviceEntry
}

func loadDeviceRegistry(dir string) *deviceRegistry {
	r := &deviceRegistry{
		path:    filepath.Join(dir, "devices.json"),
		devices: make(map[string]*DeviceEntry),
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return r
	}
	var list []*DeviceEntry
	if err := json.Unmarshal(data, &list); err != nil {
		return r
	}
	for _, e := range list {
		if e != nil && e.ID != "" && e.Index > 0 {
			r.devices[e.ID] = e
		}
	}
	return r
}

func (r *deviceRegistry) save() {
	data, err := json.MarshalIndent(r.list(), "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(r.path), 0o755)
	_ = os.WriteFile(r.path, data, 0o644)
}

func (r *deviceRegistry) list() []*DeviceEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*DeviceEntry, 0, len(r.devices))
	for _, e := range r.devices {
		cp := *e
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out
}

// indexFor returns the stored camera index for a known device, or 0.
func (r *deviceRegistry) indexFor(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.devices[id]; ok {
		return e.Index
	}
	return 0
}

// allocateIndex returns the lowest index not claimed by any known device.
func (r *deviceRegistry) allocateIndex() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := make(map[int]bool)
	for _, e := range r.devices {
		taken[e.Index] = true
	}
	i := 1
	for taken[i] {
		i++
	}
	return i
}

// touch records the device as just seen and returns its index. A brand-new
// device gets a default name.
func (r *deviceRegistry) touch(id string, index int, name string) int {
	r.mu.Lock()
	if e, ok := r.devices[id]; ok {
		e.LastSeen = time.Now().Unix()
		if name != "" {
			e.Name = name
		}
		index = e.Index
	} else {
		if name == "" {
			name = fmt.Sprintf("Camera %d", index)
		}
		r.devices[id] = &DeviceEntry{ID: id, Index: index, Name: name, LastSeen: time.Now().Unix()}
	}
	r.mu.Unlock()
	r.save()
	return index
}

// markSeen records the device as recently seen without assigning a camera
// index. Used in dynamic URL mode, where each connection gets a fresh index.
func (r *deviceRegistry) markSeen(id string) {
	r.mu.Lock()
	if e, ok := r.devices[id]; ok {
		e.LastSeen = time.Now().Unix()
	} else {
		r.devices[id] = &DeviceEntry{ID: id, Index: 0, Name: "", LastSeen: time.Now().Unix()}
	}
	r.mu.Unlock()
	r.save()
}

func (r *deviceRegistry) setName(id, name string) {
	if id == "" || name == "" {
		return
	}
	r.mu.Lock()
	if e, ok := r.devices[id]; ok {
		e.Name = name
		e.LastSeen = time.Now().Unix()
		r.mu.Unlock()
		r.save()
		return
	}
	r.mu.Unlock()
}

func (r *deviceRegistry) remove(id string) {
	r.mu.Lock()
	delete(r.devices, id)
	r.mu.Unlock()
	r.save()
}
