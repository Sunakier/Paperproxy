package bufio

import (
	"bufio"
	"net"
	"sync/atomic"
	"testing"
)

type testByteTracker struct {
	upload   atomic.Int64
	download atomic.Int64
}

func (t *testByteTracker) AddUpload(n int64)   { t.upload.Add(n) }
func (t *testByteTracker) AddDownload(n int64) { t.download.Add(n) }
func (t *testByteTracker) AddUploadPacket()    {}
func (t *testByteTracker) AddDownloadPacket()  {}

func TestCopyConn(t *testing.T) {
	aa, ab := net.Pipe()
	ba, bb := net.Pipe()
	defer aa.Close()
	defer bb.Close()
	go CopyConn(ab, ba)

	aa.Write([]byte("hello world\r\n"))
	bScanner := bufio.NewScanner(bb)
	if !bScanner.Scan() {
		t.Fail()
	}
	if bScanner.Text() != "hello world" {
		t.Fail()
	}

	bb.Write([]byte("nice to meet you\r\n"))
	aScanner := bufio.NewScanner(aa)
	if !aScanner.Scan() {
		t.Fail()
	}
	if aScanner.Text() != "nice to meet you" {
		t.Fail()
	}
}

func TestCopyConnWithBufferAndTracker(t *testing.T) {
	clientA, proxyA := net.Pipe()
	proxyB, clientB := net.Pipe()
	defer clientA.Close()
	defer clientB.Close()
	tracker := &testByteTracker{}
	done := make(chan struct{})
	go func() {
		_ = CopyConnWithBufferAndTracker(proxyB, proxyA, 1024, tracker)
		close(done)
	}()
	if _, err := clientA.Write([]byte("upload")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len("upload"))
	if _, err := clientB.Read(buffer); err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.Write([]byte("download")); err != nil {
		t.Fatal(err)
	}
	buffer = make([]byte, len("download"))
	if _, err := clientA.Read(buffer); err != nil {
		t.Fatal(err)
	}
	clientA.Close()
	clientB.Close()
	<-done
	if tracker.upload.Load() != int64(len("upload")) || tracker.download.Load() != int64(len("download")) {
		t.Fatalf("unexpected byte counts: up=%d down=%d", tracker.upload.Load(), tracker.download.Load())
	}
}
