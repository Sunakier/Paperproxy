package stats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// history contains completed sessions only. A ring keeps the latest records
// without repeatedly allocating and copying the whole window on busy servers.
type history struct {
	total       uint64
	upload      int64
	download    int64
	packetsUp   uint64
	packetsDown uint64
	invalid     uint64
	recent      []Record
	next        int
}

func (h *history) add(record Record) {
	h.total++
	h.upload += record.BytesUp
	h.download += record.BytesDown
	h.packetsUp += record.PacketsUp
	h.packetsDown += record.PacketsDown
	if len(h.recent) < recentRecordLimit {
		h.recent = append(h.recent, record)
		return
	}
	h.recent[h.next] = record
	h.next = (h.next + 1) % recentRecordLimit
}

// records returns a chronological copy of the last limit entries.
func (h *history) records(limit int) []Record {
	n := len(h.recent)
	if limit <= 0 || limit > n {
		limit = n
	}
	records := make([]Record, limit)
	if limit > 0 {
		start := (h.next + n - limit) % n
		first := copy(records, h.recent[start:])
		copy(records[first:], h.recent)
	}
	return records
}

// SetRecordPath opens an append-only JSONL file. It replaces the completed
// history only after a successful load, preserving any in-flight sessions.
// An empty path turns off persistence without resetting current counters.
func (c *Collector) SetRecordPath(path string) error {
	if c == nil {
		return errors.New("nil stats collector")
	}
	path = filepath.Clean(path)
	if path == "." {
		return c.Close()
	}
	c.fileMu.Lock()
	defer c.fileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0640)
	if err != nil {
		return err
	}
	h, needSeparator, err := readHistory(file)
	if err != nil {
		_ = file.Close()
		return err
	}
	c.mu.Lock()
	old := c.recordFile
	c.recordFile, c.needSeparator = file, needSeparator
	c.history = h
	c.recordError, c.recordWriteErrors = "", 0
	c.mu.Unlock()
	if old != nil {
		return old.Close()
	}
	return nil
}

// A crash may leave a torn final line. Count malformed rows, continue past
// oversized ones, and ensure the next record always starts on its own line.
func readHistory(file io.Reader) (h history, needSeparator bool, err error) {
	reader := bufio.NewReaderSize(file, 1<<20)
	for {
		line, readErr := reader.ReadSlice('\n')
		if readErr == bufio.ErrBufferFull {
			h.invalid++
			for readErr == bufio.ErrBufferFull {
				_, readErr = reader.ReadSlice('\n')
			}
			if readErr == io.EOF {
				return h, true, nil
			}
			line = nil
		}
		if readErr != nil && readErr != io.EOF {
			return h, false, readErr
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var record Record
			if json.Unmarshal(line, &record) != nil || record.ID == "" || record.BytesUp < 0 || record.BytesDown < 0 {
				h.invalid++
			} else {
				h.add(record)
			}
		}
		if readErr == io.EOF {
			return h, len(line) > 0, nil
		}
	}
}

// appendRecord is called with fileMu held and no in-memory lock, so slow
// storage never blocks new connections or snapshots.
func (c *Collector) appendRecord(record Record) {
	var err error
	if c.needSeparator {
		_, err = c.recordFile.WriteString("\n")
	}
	if err == nil {
		err = json.NewEncoder(c.recordFile).Encode(record)
	}
	c.needSeparator = err != nil
	if err != nil {
		c.mu.Lock()
		c.recordError = err.Error()
		c.recordWriteErrors++
		c.mu.Unlock()
	}
}

func (c *Collector) Close() error {
	if c == nil {
		return nil
	}
	c.fileMu.Lock()
	defer c.fileMu.Unlock()
	c.mu.Lock()
	file := c.recordFile
	c.recordFile = nil
	c.mu.Unlock()
	if file == nil {
		return nil
	}
	return file.Close()
}
