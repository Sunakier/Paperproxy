package adapter

import (
	"encoding/hex"
	"github.com/layou233/zbproxy/v3/lines"
	"net/netip"
	"strconv"
	"strings"

	"github.com/layou233/zbproxy/v3/common/console/color"
	"github.com/layou233/zbproxy/v3/common/stats"

	"github.com/zhangyunhao116/fastrand"
)

type Protocol = uint8

/*var (
	greenPlus = color.Apply(color.FgHiGreen, "[+]")
	redMinus  = color.Apply(color.FgHiRed, "[-]")
)*/

type Metadata struct {
	ConnectionID        string
	ServiceName         string
	SniffedProtocol     Protocol
	SourceAddress       netip.AddrPort
	DestinationHostname string
	DestinationPort     uint16
	RelayBufferSize     int
	Stats               *stats.Tracker
	Line                *lines.Choice
	SRV                 *SRVMetadata
	Minecraft           *MinecraftMetadata
	TLS                 *TLSMetadata
	Custom              map[string]any
}

func (m *Metadata) GenerateID() {
	id := int64(fastrand.Int31())
	idColor := fastrand.Int31n(int32(len(color.List)))
	m.ConnectionID = color.Apply(color.List[idColor], "["+strconv.FormatInt(id, 10)+"]")
}

type MinecraftMetadata struct {
	ProtocolVersion      uint
	PlayerName           string
	OriginDestination    string
	RewrittenDestination string
	fmlMarkup            string
	OriginPort           uint16
	RewrittenPort        uint16
	UUID                 [16]byte
	NextState            int8
	SniffPosition        int
}

func (m *MinecraftMetadata) Valid() bool {
	return 0 < m.NextState
}

func (m *MinecraftMetadata) UUIDString() string {
	if m == nil {
		return ""
	}
	var zero [16]byte
	if m.UUID == zero {
		return ""
	}
	var output [36]byte
	encoded := hex.EncodeToString(m.UUID[:])
	copy(output[0:8], encoded[0:8])
	copy(output[9:13], encoded[8:12])
	copy(output[14:18], encoded[12:16])
	copy(output[19:23], encoded[16:20])
	copy(output[24:36], encoded[20:32])
	output[8], output[13], output[18], output[23] = '-', '-', '-', '-'
	return string(output[:])
}

func (m *Metadata) UpdateStatsIdentity() {
	if m == nil || m.Stats == nil || m.Minecraft == nil {
		return
	}
	m.Stats.SetIdentity(m.Minecraft.PlayerName, m.Minecraft.UUIDString())
}

func (m *MinecraftMetadata) IsFML() bool {
	return strings.IndexByte(m.OriginDestination, 0) != -1
}

func (m *MinecraftMetadata) CleanOriginDestination() (clean string) {
	clean, m.fmlMarkup, _ = strings.Cut(m.OriginDestination, "\x00")
	return
}

func (m *MinecraftMetadata) FMLMarkup() string {
	if m.fmlMarkup == "" {
		_, m.fmlMarkup, _ = strings.Cut(m.OriginDestination, "\x00")
	}
	return m.fmlMarkup
}

type TLSMetadata struct {
	SNI string
}

type SRVMetadata struct {
	ServiceName string
}
