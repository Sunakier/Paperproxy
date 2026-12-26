package lines

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/common/buf"
	"github.com/layou233/zbproxy/v3/common/mcprotocol"
)

// A one-slot cache per upstream bounds memory even if clients send arbitrary
// protocol versions. Never replay another endpoint's or version's response.
type statusCache struct {
	mu      sync.Mutex
	address string
	version uint
	until   time.Time
	data    []byte
	err     error
	ready   chan struct{}
}

func (c *Choice) Status(ctx context.Context, version uint) ([]byte, time.Duration, error) {
	s := c.cache
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	for {
		s.mu.Lock()
		if s.version == version && s.address == c.Address && time.Now().Before(s.until) {
			data, err := s.data, s.err
			s.mu.Unlock()
			return data, 0, err
		}
		if s.ready == nil {
			s.ready = make(chan struct{})
			s.mu.Unlock()
			break
		}
		ready := s.ready
		s.mu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	data, dial, err := c.fetch(ctx, version)
	ttl := 5 * time.Second
	if err != nil {
		ttl = 500 * time.Millisecond
	}
	s.mu.Lock()
	s.data, s.version, s.address, s.until, s.err = data, version, c.Address, time.Now().Add(ttl), err
	close(s.ready)
	s.ready = nil
	s.mu.Unlock()
	return data, dial, err
}

func (c *Choice) fetch(ctx context.Context, version uint) ([]byte, time.Duration, error) {
	start := time.Now()
	conn, err := c.Dialer.DialContext(ctx, "tcp", c.Address)
	dial := time.Since(start)
	if err != nil {
		return nil, dial, err
	}
	defer conn.Close()
	data, err := queryStatus(ctx, conn, c.Host, c.Port, version)
	return data, dial, err
}

// The status probe never sends player credentials or login data.
func queryStatus(ctx context.Context, conn net.Conn, host string, port uint16, version uint) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	request := buf.NewSize(512)
	defer request.Release()
	request.Reset(mcprotocol.MaxVarIntLen)
	if err := mcprotocol.WriteToPacket(request, byte(0), mcprotocol.VarInt(version), host, port, byte(mcprotocol.IntentStatus)); err != nil {
		return nil, err
	}
	mcprotocol.AppendPacketLength(request, request.Len())
	request.WriteByte(1)
	request.WriteByte(0)
	if n, err := conn.Write(request.Bytes()); err != nil {
		return nil, err
	} else if n != request.Len() {
		return nil, errors.New("状态请求发送不完整")
	}
	reader := bufio.NewReader(conn)
	frame, _, err := mcprotocol.ReadVarIntFrom(reader)
	if err != nil {
		return nil, err
	}
	if frame < 4 || frame > 128*1024 {
		return nil, errors.New("状态包大小无效")
	}
	id, idBytes, err := mcprotocol.ReadVarIntFrom(reader)
	if err != nil || id != 0 {
		return nil, errors.New("未收到 Minecraft 状态包")
	}
	size, sizeBytes, err := mcprotocol.ReadVarIntFrom(reader)
	if err != nil || size < 2 || int64(size)+idBytes+sizeBytes != int64(frame) {
		return nil, errors.New("Minecraft 状态包长度无效")
	}
	raw := make([]byte, int(size))
	if _, err = io.ReadFull(reader, raw); err != nil {
		return nil, err
	}
	var status struct {
		Description json.RawMessage `json:"description"`
	}
	if json.Unmarshal(raw, &status) != nil || len(status.Description) == 0 {
		return nil, errors.New("无效的 Minecraft 状态响应")
	}
	return raw, nil
}
