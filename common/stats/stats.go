// Package stats provides low-overhead connection accounting for the proxy and
// the optional administration panel.
package stats

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const recentRecordLimit = 500

type ConnectionInfo struct {
	ID         string
	Service    string
	RemoteAddr string
	StartedAt  time.Time
}

type ConnectionSnapshot struct {
	ID          string    `json:"id"`
	Service     string    `json:"service"`
	RemoteAddr  string    `json:"remoteAddr"`
	Username    string    `json:"username,omitempty"`
	UUID        string    `json:"uuid,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	BytesUp     int64     `json:"bytesUp"`
	BytesDown   int64     `json:"bytesDown"`
	PacketsUp   uint64    `json:"packetsUp"`
	PacketsDown uint64    `json:"packetsDown"`
}

type Record struct {
	ID          string    `json:"id"`
	Service     string    `json:"service"`
	RemoteAddr  string    `json:"remoteAddr"`
	Username    string    `json:"username,omitempty"`
	UUID        string    `json:"uuid,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	EndedAt     time.Time `json:"endedAt"`
	DurationMS  int64     `json:"durationMs"`
	BytesUp     int64     `json:"bytesUp"`
	BytesDown   int64     `json:"bytesDown"`
	PacketsUp   uint64    `json:"packetsUp"`
	PacketsDown uint64    `json:"packetsDown"`
}

type Snapshot struct {
	Timestamp         time.Time            `json:"timestamp"`
	ActiveConnections int                  `json:"activeConnections"`
	TotalConnections  uint64               `json:"totalConnections"`
	TotalBytesUp      int64                `json:"totalBytesUp"`
	TotalBytesDown    int64                `json:"totalBytesDown"`
	TotalPacketsUp    uint64               `json:"totalPacketsUp"`
	TotalPacketsDown  uint64               `json:"totalPacketsDown"`
	Active            []ConnectionSnapshot `json:"active"`
	Recent            []Record             `json:"recent"`
}

// Tracker is attached to one inbound connection. It is safe to update from
// both relay goroutines.
type Tracker struct {
	info        ConnectionInfo
	identityMu  sync.RWMutex
	username    string
	uuid        string
	upload      atomic.Int64
	download    atomic.Int64
	packetsUp   atomic.Uint64
	packetsDown atomic.Uint64
	ended       atomic.Bool
}

func (t *Tracker) AddUpload(n int64) {
	if t != nil && n > 0 {
		t.upload.Add(n)
	}
}

func (t *Tracker) AddDownload(n int64) {
	if t != nil && n > 0 {
		t.download.Add(n)
	}
}

func (t *Tracker) AddUploadPacket() {
	if t != nil {
		t.packetsUp.Add(1)
	}
}

func (t *Tracker) AddDownloadPacket() {
	if t != nil {
		t.packetsDown.Add(1)
	}
}

func (t *Tracker) SetIdentity(username, uuid string) {
	if t == nil {
		return
	}
	t.identityMu.Lock()
	t.username = username
	t.uuid = uuid
	t.identityMu.Unlock()
}

func (t *Tracker) SetRemoteAddr(remoteAddr string) {
	if t == nil {
		return
	}
	t.identityMu.Lock()
	t.info.RemoteAddr = remoteAddr
	t.identityMu.Unlock()
}

func (t *Tracker) snapshot() ConnectionSnapshot {
	t.identityMu.RLock()
	username, uuid, remoteAddr := t.username, t.uuid, t.info.RemoteAddr
	t.identityMu.RUnlock()
	return ConnectionSnapshot{
		ID:          t.info.ID,
		Service:     t.info.Service,
		RemoteAddr:  remoteAddr,
		Username:    username,
		UUID:        uuid,
		StartedAt:   t.info.StartedAt,
		BytesUp:     t.upload.Load(),
		BytesDown:   t.download.Load(),
		PacketsUp:   t.packetsUp.Load(),
		PacketsDown: t.packetsDown.Load(),
	}
}

type Collector struct {
	mu               sync.RWMutex
	active           map[string]*Tracker
	recent           []Record
	recordFile       *os.File
	recordPath       string
	sequence         atomic.Uint64
	total            atomic.Uint64
	totalUpload      atomic.Int64
	totalDownload    atomic.Int64
	totalPacketsUp   atomic.Uint64
	totalPacketsDown atomic.Uint64
}

func NewCollector() *Collector {
	return &Collector{active: make(map[string]*Tracker)}
}

// SetRecordPath enables append-only JSONL records. Existing records are loaded
// into the in-memory recent window when the file is present.
func (c *Collector) SetRecordPath(path string) error {
	if c == nil {
		return errors.New("nil stats collector")
	}
	path = filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.recordFile != nil {
		_ = c.recordFile.Close()
		c.recordFile = nil
	}
	c.recordPath = ""
	if path == "." || path == "" {
		return nil
	}
	c.recent = nil
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := c.loadRecordsLocked(path); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	c.recordFile = file
	c.recordPath = path
	return nil
}

func (c *Collector) loadRecordsLocked(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var record Record
		if json.Unmarshal(scanner.Bytes(), &record) == nil {
			c.total.Add(1)
			c.totalUpload.Add(record.BytesUp)
			c.totalDownload.Add(record.BytesDown)
			c.totalPacketsUp.Add(record.PacketsUp)
			c.totalPacketsDown.Add(record.PacketsDown)
			c.recent = append(c.recent, record)
			if len(c.recent) > recentRecordLimit {
				c.recent = c.recent[len(c.recent)-recentRecordLimit:]
			}
		}
	}
	return scanner.Err()
}

func (c *Collector) Begin(info ConnectionInfo) *Tracker {
	if c == nil {
		return nil
	}
	if info.StartedAt.IsZero() {
		info.StartedAt = time.Now().UTC()
	}
	if info.ID == "" {
		info.ID = "connection-" + formatSequence(c.sequence.Add(1))
	}
	tracker := &Tracker{info: info}
	c.mu.Lock()
	c.active[info.ID] = tracker
	c.mu.Unlock()
	c.total.Add(1)
	return tracker
}

func (c *Collector) End(tracker *Tracker) {
	if c == nil || tracker == nil || !tracker.ended.CompareAndSwap(false, true) {
		return
	}
	endedAt := time.Now().UTC()
	snapshot := tracker.snapshot()
	record := Record{
		ID:         snapshot.ID,
		Service:    snapshot.Service,
		RemoteAddr: snapshot.RemoteAddr,
		Username:   snapshot.Username,
		UUID:       snapshot.UUID,
		StartedAt:  snapshot.StartedAt,
		EndedAt:    endedAt,
		DurationMS: endedAt.Sub(snapshot.StartedAt).Milliseconds(),
		BytesUp:    snapshot.BytesUp,
		BytesDown:  snapshot.BytesDown,
	}
	c.totalUpload.Add(record.BytesUp)
	c.totalDownload.Add(record.BytesDown)
	c.totalPacketsUp.Add(record.PacketsUp)
	c.totalPacketsDown.Add(record.PacketsDown)
	c.mu.Lock()
	if current, ok := c.active[record.ID]; ok && current == tracker {
		delete(c.active, record.ID)
	}
	c.recent = append(c.recent, record)
	if len(c.recent) > recentRecordLimit {
		c.recent = c.recent[len(c.recent)-recentRecordLimit:]
	}
	if c.recordFile != nil {
		if data, err := json.Marshal(record); err == nil {
			_, _ = c.recordFile.Write(append(data, '\n'))
		}
	}
	c.mu.Unlock()
}

func (c *Collector) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{Timestamp: time.Now().UTC()}
	}
	c.mu.RLock()
	active := make([]ConnectionSnapshot, 0, len(c.active))
	activeUpload, activeDownload := int64(0), int64(0)
	activePacketsUp, activePacketsDown := uint64(0), uint64(0)
	for _, tracker := range c.active {
		connection := tracker.snapshot()
		active = append(active, connection)
		activeUpload += connection.BytesUp
		activeDownload += connection.BytesDown
		activePacketsUp += connection.PacketsUp
		activePacketsDown += connection.PacketsDown
	}
	recent := make([]Record, len(c.recent))
	copy(recent, c.recent)
	c.mu.RUnlock()
	return Snapshot{
		Timestamp:         time.Now().UTC(),
		ActiveConnections: len(active),
		TotalConnections:  c.total.Load(),
		TotalBytesUp:      c.totalUpload.Load() + activeUpload,
		TotalBytesDown:    c.totalDownload.Load() + activeDownload,
		TotalPacketsUp:    c.totalPacketsUp.Load() + activePacketsUp,
		TotalPacketsDown:  c.totalPacketsDown.Load() + activePacketsDown,
		Active:            active,
		Recent:            recent,
	}
}

func (c *Collector) Records(limit int) []Record {
	if c == nil {
		return nil
	}
	if limit <= 0 || limit > recentRecordLimit {
		limit = recentRecordLimit
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	start := len(c.recent) - limit
	if start < 0 {
		start = 0
	}
	records := make([]Record, len(c.recent[start:]))
	copy(records, c.recent[start:])
	return records
}

func (c *Collector) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.recordFile == nil {
		return nil
	}
	err := c.recordFile.Close()
	c.recordFile = nil
	return err
}

func formatSequence(value uint64) string {
	const hex = "0123456789abcdef"
	var output [16]byte
	for i := len(output) - 1; i >= 0; i-- {
		output[i] = hex[value&0xf]
		value >>= 4
	}
	return string(output[:])
}
