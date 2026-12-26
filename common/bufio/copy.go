package bufio

import (
	"fmt"
	"io"
	"net"
	"os"
	"runtime"

	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/buf"
)

func CopyConn(remote net.Conn, local net.Conn) error {
	return CopyConnWithBuffer(remote, local, 0)
}

// CopyConnWithBuffer relays both directions. bufferSize is used by the
// userspace path on platforms without TCP zero-copy. A zero value uses the
// conservative default.
func CopyConnWithBuffer(remote net.Conn, local net.Conn, bufferSize int) error {
	return CopyConnWithBufferAndTracker(remote, local, bufferSize, nil)
}

// ByteTracker counts completed writes, not TCP or Minecraft packets. A tracker
// can optionally implement LiveAccounting() bool to allow delayed accounting
// on platforms with a zero-copy path.
type ByteTracker interface {
	AddUpload(int64)
	AddDownload(int64)
	AddUploadPacket()
	AddDownloadPacket()
}

// CopyConnWithBufferAndTracker is CopyConnWithBuffer with directional byte
// accounting for the administration panel.
func CopyConnWithBufferAndTracker(remote net.Conn, local net.Conn, bufferSize int, tracker ByteTracker) error {
	bufferSize = normalizeBufferSize(bufferSize)
	// Closing a CachedConn releases its read buffer. Only the reader may do
	// that while the opposite direction interrupts it by closing the socket.
	remoteSocket, localSocket := remote, local
	if cached, ok := remote.(*CachedConn); ok {
		remoteSocket = cached.Conn
		defer cached.Release()
	}
	if cached, ok := local.(*CachedConn); ok {
		localSocket = cached.Conn
		defer cached.Release()
	}
	done := make(chan struct{})
	var errLocal, errRemote error
	go func() {
		_, errRemote = copyBuffer(local, remote, nil, bufferSize, tracker, false)
		localSocket.Close()
		close(done)
	}()
	_, errLocal = copyBuffer(remote, local, nil, bufferSize, tracker, true)
	remoteSocket.Close()
	<-done
	if errLocal != nil && errRemote != nil {
		return fmt.Errorf("relay connections: download: %w | upload: %w", errRemote, errLocal)
	}
	if errLocal != nil {
		return fmt.Errorf("relay connections: upload: %w", errLocal)
	}
	if errRemote != nil {
		return fmt.Errorf("relay connections: download: %w", errRemote)
	}
	return nil
}

const (
	defaultRelayBufferSize = 16 * 1024
	maxRelayBufferSize     = 4 * 1024 * 1024
)

func normalizeBufferSize(size int) int {
	if size <= 0 {
		return defaultRelayBufferSize
	}
	if size > maxRelayBufferSize {
		return maxRelayBufferSize
	}
	return size
}

func Copy(destination io.Writer, source io.Reader) (written int64, err error) {
	return CopyBuffer(destination, source, nil)
}

func CopyBuffer(destination io.Writer, source io.Reader, buffer *buf.Buffer) (written int64, err error) {
	return copyBuffer(destination, source, buffer, defaultRelayBufferSize, nil, false)
}

func trackWrite(tracker ByteTracker, n int64, upload bool) {
	if tracker == nil || n <= 0 {
		return
	}
	if upload {
		tracker.AddUpload(n)
		tracker.AddUploadPacket()
	} else {
		tracker.AddDownload(n)
		tracker.AddDownloadPacket()
	}
}

func copyBuffer(destination io.Writer, source io.Reader, buffer *buf.Buffer, bufferSize int, tracker ByteTracker, upload bool) (written int64, err error) {
	for {
		destination, source = common.UnwrapWriter(destination), common.UnwrapReader(source)
		if cachedConn, isSourceCachedConn := source.(*CachedConn); isSourceCachedConn {
			if cachedConn.cache == nil || cachedConn.cache.Len() == 0 {
				source = cachedConn.Conn
				cachedConn.Release()
				continue
			}
			// Buffer.WriteTo does not consume its input. Advance explicitly so
			// sniffed bytes are relayed once, including on a short write.
			n, writeErr := cachedConn.cache.WriteTo(destination)
			cachedConn.cache.Advance(int(n))
			written += n
			trackWrite(tracker, n, upload)
			if writeErr != nil {
				return written, writeErr
			}
			if !cachedConn.cache.IsEmpty() {
				return written, io.ErrShortWrite
			}
			source = cachedConn.Conn
			cachedConn.Release()
			continue
		}
		break
	}
	// io.Copy returns its byte count only at EOF. Live trackers need incremental
	// updates. Keep the fast path for headless collectors and nil trackers.
	live := tracker != nil
	if policy, ok := tracker.(interface{ LiveAccounting() bool }); ok {
		live = policy.LiveAccounting()
	}
	if !live && (runtime.GOOS == "linux" || runtime.GOOS == "android") {
		if destinationTCPConn, isDestinationTCP := destination.(*net.TCPConn); isDestinationTCP {
			switch typedSource := source.(type) {
			case *net.TCPConn, *net.UnixConn, *os.File:
				var n int64
				n, err = io.Copy(destinationTCPConn, typedSource)
				written += n
				trackWrite(tracker, n, upload)
				switch common.Unwrap(err) {
				case io.EOF, net.ErrClosed:
					err = nil
				}
				return
			}
		}
	}
	if buffer == nil {
		buffer = buf.NewSize(bufferSize)
		defer buffer.Release()
	}
	for {
		buffer.Reset(0) // TODO: headroom support
		var nRead, nWrite int64
		var errWrite error
		nRead, err = buffer.ReadOnceFrom(source)
		if nRead > 0 {
			nWrite, errWrite = buffer.WriteTo(destination)
			written += nWrite
			trackWrite(tracker, nWrite, upload)
			if errWrite != nil {
				return written, errWrite
			}
			if nWrite != nRead {
				return written, io.ErrShortWrite
			}
		}
		if err != nil {
			switch common.Unwrap(err) {
			case io.EOF, net.ErrClosed:
				err = nil
			}
			break
		}
	}
	return
}
