// Package stats provides low-overhead connection accounting for the proxy and
// the optional administration panel.
package stats

import (
	"os"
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
	Outbound    string    `json:"outbound"`
	Upstream    string    `json:"upstream"`
	Egress      string    `json:"egress"`
	DialMS      float64   `json:"dialMs"`
	StatusMS    float64   `json:"statusMs,omitempty"`
	Cached      bool      `json:"cached,omitempty"`
	Kind        string    `json:"kind"`
	Error       string    `json:"error"`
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
	Outbound    string    `json:"outbound"`
	Upstream    string    `json:"upstream"`
	Egress      string    `json:"egress"`
	DialMS      float64   `json:"dialMs"`
	StatusMS    float64   `json:"statusMs,omitempty"`
	Cached      bool      `json:"cached,omitempty"`
	Kind        string    `json:"kind"`
	Error       string    `json:"error"`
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
	RecordError       string               `json:"recordError,omitempty"`
	RecordWriteErrors uint64               `json:"recordWriteErrors"`
	InvalidRecords    uint64               `json:"invalidRecords"`
}

// Tracker is attached to one inbound connection. It is safe to update from
// both relay goroutines.
type Tracker struct {
	mu          sync.RWMutex
	info        ConnectionSnapshot
	live        bool
	upload      atomic.Int64
	download    atomic.Int64
	packetsUp   atomic.Uint64
	packetsDown atomic.Uint64
}

// LiveAccounting is fixed at Begin. When the panel has enabled traffic
// records, the relay must publish incremental bytes even on long connections.
func (t *Tracker) LiveAccounting() bool { return t != nil && t.live }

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
	t.mu.Lock()
	t.info.Username, t.info.UUID = username, uuid
	t.mu.Unlock()
}

func (t *Tracker) SetRemoteAddr(remoteAddr string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.info.RemoteAddr = remoteAddr
	t.mu.Unlock()
}

func (t *Tracker) SetRoute(outbound, upstream, egress string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.info.Outbound, t.info.Upstream, t.info.Egress = outbound, upstream, egress
	t.mu.Unlock()
}

// SetDial records the latest attempt. Callers must pass a credential-free error
// because this string is displayed to operators and persisted in JSONL.
func (t *Tracker) SetDial(duration time.Duration, err error) {
	if t == nil {
		return
	}
	var message string
	if err != nil {
		message = err.Error()
	}
	t.mu.Lock()
	t.info.DialMS, t.info.Error = float64(duration)/float64(time.Millisecond), message
	t.mu.Unlock()
}

func (t *Tracker) SetStatus(elapsed time.Duration, cached bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.info.StatusMS, t.info.Cached = float64(elapsed)/float64(time.Millisecond), cached
	t.mu.Unlock()
}

func (t *Tracker) SetKind(kind string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.info.Kind = kind
	t.mu.Unlock()
}

func (t *Tracker) snapshot() ConnectionSnapshot {
	t.mu.RLock()
	info := t.info
	t.mu.RUnlock()
	info.BytesUp, info.BytesDown = t.upload.Load(), t.download.Load()
	info.PacketsUp, info.PacketsDown = t.packetsUp.Load(), t.packetsDown.Load()
	return info
}

type Collector struct {
	// fileMu serializes record commits, reloads and closes. Never take it
	// while holding mu. Snapshot and Begin need only the in-memory lock.
	fileMu            sync.Mutex
	mu                sync.RWMutex
	active            map[string]*Tracker
	sequence          uint64
	history           history
	recordFile        *os.File
	needSeparator     bool
	recordError       string
	recordWriteErrors uint64
}

func NewCollector() *Collector {
	return &Collector{active: make(map[string]*Tracker)}
}

func (c *Collector) Begin(info ConnectionInfo) *Tracker {
	if c == nil {
		return nil
	}
	if info.StartedAt.IsZero() {
		info.StartedAt = time.Now().UTC()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A caller-provided ID may collide. Never evict a live connection.
	for info.ID == "" || c.active[info.ID] != nil {
		c.sequence++
		info.ID = "connection-" + formatSequence(c.sequence)
	}
	tracker := &Tracker{
		live: c.recordFile != nil,
		info: ConnectionSnapshot{
			ID: info.ID, Service: info.Service,
			RemoteAddr: info.RemoteAddr, StartedAt: info.StartedAt,
		},
	}
	c.active[info.ID] = tracker
	return tracker
}

func (c *Collector) End(tracker *Tracker) {
	if c == nil || tracker == nil {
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
		Outbound:   snapshot.Outbound,
		Upstream:   snapshot.Upstream,
		Egress:     snapshot.Egress,
		DialMS:     snapshot.DialMS,
		StatusMS:   snapshot.StatusMS, Cached: snapshot.Cached,
		Kind:        snapshot.Kind,
		Error:       snapshot.Error,
		StartedAt:   snapshot.StartedAt,
		EndedAt:     endedAt,
		DurationMS:  endedAt.Sub(snapshot.StartedAt).Milliseconds(),
		BytesUp:     snapshot.BytesUp,
		BytesDown:   snapshot.BytesDown,
		PacketsUp:   snapshot.PacketsUp,
		PacketsDown: snapshot.PacketsDown,
	}
	c.fileMu.Lock()
	defer c.fileMu.Unlock()
	c.mu.Lock()
	if c.active[record.ID] != tracker {
		c.mu.Unlock()
		return
	}
	// Move active bytes into history atomically with respect to Snapshot.
	delete(c.active, record.ID)
	c.history.add(record)
	c.mu.Unlock()
	if c.recordFile != nil {
		c.appendRecord(record)
	}
}

func (c *Collector) Snapshot() Snapshot { return c.SnapshotWithRecords(true) }

// SnapshotWithRecords avoids copying the entire history on every live poll.
func (c *Collector) SnapshotWithRecords(includeRecent bool) Snapshot {
	if c == nil {
		return Snapshot{Timestamp: time.Now().UTC()}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := Snapshot{
		Timestamp:         time.Now().UTC(),
		ActiveConnections: len(c.active),
		TotalConnections:  c.history.total + uint64(len(c.active)),
		TotalBytesUp:      c.history.upload,
		TotalBytesDown:    c.history.download,
		TotalPacketsUp:    c.history.packetsUp,
		TotalPacketsDown:  c.history.packetsDown,
		Active:            make([]ConnectionSnapshot, 0, len(c.active)),
		Recent:            []Record{},
		RecordError:       c.recordError,
		RecordWriteErrors: c.recordWriteErrors,
		InvalidRecords:    c.history.invalid,
	}
	if includeRecent {
		out.Recent = c.history.records(recentRecordLimit)
	}
	for _, tracker := range c.active {
		conn := tracker.snapshot()
		out.Active = append(out.Active, conn)
		out.TotalBytesUp += conn.BytesUp
		out.TotalBytesDown += conn.BytesDown
		out.TotalPacketsUp += conn.PacketsUp
		out.TotalPacketsDown += conn.PacketsDown
	}
	return out
}

func (c *Collector) Records(limit int) []Record {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.history.records(limit)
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
