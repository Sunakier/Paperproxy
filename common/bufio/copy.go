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

// ByteTracker receives bytes sent from the local side to the remote side and
// vice versa. It is deliberately a small interface so the relay package does
// not depend on the statistics implementation.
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
	done := make(chan struct{})
	var errLocal, errRemote error
	go func() {
		buffer := buf.NewSize(bufferSize)
		_, errRemote = copyBuffer(local, remote, buffer, tracker, false)
		buffer.Release()
		local.Close()
		close(done)
	}()
	buffer := buf.NewSize(bufferSize)
	_, errLocal = copyBuffer(remote, local, buffer, tracker, true)
	buffer.Release()
	remote.Close()
	<-done
	if errLocal != nil || errRemote != nil {
		return fmt.Errorf("relay connections: download: %w | upload: %w", errRemote, errLocal)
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
	return copyBuffer(destination, source, buffer, nil, false)
}

func copyBuffer(destination io.Writer, source io.Reader, buffer *buf.Buffer, tracker ByteTracker, upload bool) (written int64, err error) {
	for {
		destination, source = common.UnwrapWriter(destination), common.UnwrapReader(source)
		if cachedConn, isSourceCachedConn := source.(*CachedConn); isSourceCachedConn {
			if cachedConn.cache == nil || cachedConn.cache.Len() == 0 {
				source = cachedConn.Conn
				cachedConn.Release()
				continue
			}
			written, err = cachedConn.cache.WriteTo(destination)
			if tracker != nil {
				if written > 0 {
					if upload {
						tracker.AddUploadPacket()
					} else {
						tracker.AddDownloadPacket()
					}
				}
				if upload {
					tracker.AddUpload(written)
				} else {
					tracker.AddDownload(written)
				}
			}
			if err != nil {
				return
			}
			continue
		}
		break
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "android" { // Linux optimizations
		if destinationTCPConn, isDestinationTCP := destination.(*net.TCPConn); isDestinationTCP {
			switch typedSource := source.(type) {
			case *net.TCPConn, *net.UnixConn, *os.File:
				var _written int64
				_written, err = io.Copy(destinationTCPConn, typedSource)
				written += _written
				if tracker != nil {
					if _written > 0 {
						if upload {
							tracker.AddUploadPacket()
						} else {
							tracker.AddDownloadPacket()
						}
					}
					if upload {
						tracker.AddUpload(_written)
					} else {
						tracker.AddDownload(_written)
					}
				}
				switch common.Unwrap(err) {
				case io.EOF, net.ErrClosed:
					err = nil
				}
				return
			}
		}
	}
	if buffer == nil {
		buffer = buf.NewSize(16 * 1024)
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
			if tracker != nil {
				if nWrite > 0 {
					if upload {
						tracker.AddUploadPacket()
					} else {
						tracker.AddDownloadPacket()
					}
				}
				if upload {
					tracker.AddUpload(nWrite)
				} else {
					tracker.AddDownload(nWrite)
				}
			}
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
