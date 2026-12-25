package minecraft

import (
	"net"
	"testing"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common/buf"
	cachedio "github.com/layou233/zbproxy/v3/common/bufio"
	"github.com/layou233/zbproxy/v3/common/mcprotocol"
)

func TestSniffModernLoginStart(t *testing.T) {
	handshake := buf.New()
	handshake.WriteByte(0)
	mcprotocol.VarInt(777).WriteToBuffer(handshake)
	mcprotocol.WriteString(handshake, "mc.example.test")
	handshake.Write([]byte{0x63, 0xdd})
	handshake.WriteByte(mcprotocol.IntentLogin)
	login := buf.New()
	login.WriteByte(0)
	mcprotocol.WriteString(login, "Alice")
	login.Write([]byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0})
	data := append(frame(handshake.Bytes()), frame(login.Bytes())...)
	handshake.Release()
	login.Release()

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		_, _ = client.Write(data)
	}()
	connection := cachedio.NewCachedConn(server)
	metadata := &adapter.Metadata{}
	if err := SniffClientHandshake(connection, metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Minecraft == nil || metadata.Minecraft.ProtocolVersion != 777 || metadata.Minecraft.PlayerName != "Alice" {
		t.Fatalf("unexpected metadata: %#v", metadata.Minecraft)
	}
	if got, want := metadata.Minecraft.UUIDString(), "12345678-9abc-def0-1234-56789abcdef0"; got != want {
		t.Fatalf("UUIDString() = %q, want %q", got, want)
	}
}

func frame(payload []byte) []byte {
	var prefix [5]byte
	value := len(payload)
	index := 0
	for value >= 0x80 {
		prefix[index] = byte(value&0x7f) | 0x80
		value >>= 7
		index++
	}
	prefix[index] = byte(value)
	index++
	return append(prefix[:index:index], payload...)
}
