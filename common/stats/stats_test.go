package stats

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCollectorTracksAndRecords(t *testing.T) {
	recordPath := filepath.Join(t.TempDir(), "traffic.jsonl")
	collector := NewCollector()
	if err := collector.SetRecordPath(recordPath); err != nil {
		t.Fatal(err)
	}
	tracker := collector.Begin(ConnectionInfo{ID: "one", Service: "minecraft", RemoteAddr: "127.0.0.1"})
	tracker.SetIdentity("Alice", "00000000-0000-4000-8000-000000000001")
	tracker.AddUpload(12)
	tracker.AddDownload(34)
	collector.End(tracker)
	collector.End(tracker)
	if got := collector.Snapshot(); got.TotalConnections != 1 || got.TotalBytesUp != 12 || got.TotalBytesDown != 34 {
		t.Fatalf("unexpected snapshot: %#v", got)
	}
	if records := collector.Records(10); len(records) != 1 || records[0].Username != "Alice" {
		t.Fatalf("unexpected records: %#v", records)
	}
	if err := collector.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		file.Close()
		t.Fatal("record file is empty")
	}
	var record Record
	if err = json.Unmarshal(scanner.Bytes(), &record); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()
	if record.BytesUp != 12 || record.BytesDown != 34 {
		t.Fatalf("unexpected persisted record: %#v", record)
	}
}
