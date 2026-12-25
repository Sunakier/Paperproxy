package adapter

import "testing"

func TestMinecraftMetadataUUIDString(t *testing.T) {
	metadata := MinecraftMetadata{UUID: [16]byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0}}
	if got, want := metadata.UUIDString(), "12345678-9abc-def0-1234-56789abcdef0"; got != want {
		t.Fatalf("UUIDString() = %q, want %q", got, want)
	}
}
