package access

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"

	"github.com/oschwald/geoip2-golang"
)

type GeoInfo struct {
	IP          string `json:"ip"`
	CountryCode string `json:"countryCode"`
	Country     string `json:"country"`
	Region      string `json:"region"`
	City        string `json:"city"`
	Allowed     bool   `json:"allowed"`
	Reason      string `json:"reason"`
	Local       bool   `json:"local"`
	Found       bool   `json:"found"`
}

type DatabaseInfo struct {
	Available  bool   `json:"available"`
	Restricted bool   `json:"restricted,omitempty"`
	Error      string `json:"error,omitempty"`
	Type       string `json:"type"`
	BuildEpoch uint   `json:"buildEpoch"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
}

// Load a bounded, immutable snapshot so replacing the file cannot change
// existing lookups or leave an open memory mapping on the database path.
func openDatabase(path string) (*geoip2.Reader, DatabaseInfo, error) {
	var info DatabaseInfo
	file, err := os.Open(path)
	if err != nil {
		return nil, info, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, info, err
	}
	if !stat.Mode().IsRegular() || stat.Size() <= 0 || stat.Size() > 256<<20 {
		return nil, info, errors.New("请选择非空且不超过 256 MiB 的普通 MMDB 文件")
	}
	data := make([]byte, stat.Size())
	if _, err = io.ReadFull(file, data); err != nil {
		return nil, info, err
	}
	reader, err := geoip2.FromBytes(data)
	if err != nil {
		if reader != nil {
			_ = reader.Close()
		}
		return nil, info, err
	}
	// Opening a valid MMDB (e.g. ASN) does not imply it supports countries.
	// This is a local capability check; a missing record is fine.
	metadata := reader.Metadata()
	if _, err := reader.Country(net.IPv4(127, 0, 0, 1)); err != nil {
		_ = reader.Close()
		return nil, info, fmt.Errorf("数据库 %s 不支持国家或地区查询，请选择 Country 或 City 数据库: %w", metadata.DatabaseType, err)
	}
	return reader, DatabaseInfo{
		Available: true, Type: metadata.DatabaseType, BuildEpoch: metadata.BuildEpoch,
		Path: path, Size: stat.Size(),
	}, nil
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func isLocal(ip netip.Addr) bool {
	return !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip)
}

func localizedName(names map[string]string) string {
	for _, lang := range []string{"zh-CN", "zh-Hans", "zh", "zh-TW", "en"} {
		if names[lang] != "" {
			return names[lang]
		}
	}
	return ""
}

func (m *IPPolicyMatcher) lookup(ip netip.Addr) (GeoInfo, error) {
	info := GeoInfo{IP: ip.String(), Local: isLocal(ip)}
	var note string
	switch {
	case info.Local:
		note = "私网或非公网地址"
	case m == nil || m.geo == nil:
		note = "未加载 GeoIP 数据库"
	case ip.Is6() && m.geo.Metadata().IPVersion == 4:
		note = "数据库不含 IPv6 数据"
	default:
		// geoip2 supports City() on Country databases, with empty city fields.
		record, err := m.geo.City(ip.AsSlice())
		if err != nil {
			return GeoInfo{}, fmt.Errorf("GeoIP 查询失败: %w", err)
		}
		info.CountryCode = strings.ToUpper(record.Country.IsoCode)
		info.Country = localizedName(record.Country.Names)
		if len(record.Subdivisions) > 0 {
			info.Region = localizedName(record.Subdivisions[0].Names)
			if info.Region == "" {
				info.Region = record.Subdivisions[0].IsoCode
			}
		}
		info.City = localizedName(record.City.Names)
		info.Found = info.CountryCode != "" || info.Country != "" || info.Region != "" || info.City != ""
		if !info.Found {
			note = "数据库中未找到归属地"
		}
	}
	info.Allowed, info.Reason = m.decision(ip, info.CountryCode)
	if note != "" {
		info.Reason = note + "，" + info.Reason
	}
	return info, nil
}
