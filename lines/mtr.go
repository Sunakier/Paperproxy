package lines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Hop reports round trip times in milliseconds. Loss is the percentage of
// probes without a reply at this TTL, not the application's packet loss rate.
type Hop struct {
	TTL   int     `json:"ttl"`
	Host  string  `json:"host"`
	Loss  float64 `json:"loss"`
	Sent  int     `json:"sent"`
	Last  float64 `json:"last"`
	Avg   float64 `json:"avg"`
	Best  float64 `json:"best"`
	Worst float64 `json:"worst"`
}

func TraceMethod() string {
	if runtime.GOOS == "windows" {
		return "icmp-tracert"
	}
	return "tcp-mtr"
}

// The caller authorizes and resolves the configured endpoint once. Pass only
// its numeric address to the tool to avoid a second DNS lookup or shell input.
func trace(ctx context.Context, addr netip.Addr, port uint16) ([]Hop, error) {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() || port == 0 {
		return nil, errors.New("诊断目标无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	family := "-4"
	if addr.Is6() {
		family = "-6"
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "tracert.exe", "-d", "-h", "24", "-w", "350", family, addr.String())
	} else {
		cmd = exec.CommandContext(ctx, "mtr", "-n", "-j", "-T", "-P", strconv.Itoa(int(port)),
			"-c", "5", "-m", "30", "-Z", "2", "-G", "2", family, addr.String())
	}
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("线路诊断已取消或超时: %w", ctx.Err())
	}
	if err != nil {
		if runtime.GOOS == "windows" {
			return nil, fmt.Errorf("无法运行 tracert: %w", err)
		}
		return nil, fmt.Errorf("无法运行 TCP MTR，请检查 mtr 的 JSON 支持和 mtr-packet 权限: %w", err)
	}
	if runtime.GOOS == "windows" {
		return parseTracert(output)
	}
	return parseMTR(output)
}

func parseMTR(output []byte) ([]Hop, error) {
	var result struct {
		Report struct {
			Hubs []struct {
				Count                 int
				Host                  string
				Loss                  float64 `json:"Loss%"`
				Snt                   int
				Last, Avg, Best, Wrst float64
			}
		}
	}
	if err := json.Unmarshal(output, &result); err != nil || len(result.Report.Hubs) == 0 {
		return nil, errors.New("MTR 未返回可读的 JSON 路由数据")
	}
	hops := make([]Hop, 0, len(result.Report.Hubs))
	for _, h := range result.Report.Hubs {
		hops = append(hops, Hop{
			TTL: h.Count, Host: h.Host, Loss: h.Loss, Sent: h.Snt,
			Last: h.Last, Avg: h.Avg, Best: h.Best, Worst: h.Wrst,
		})
	}
	return hops, nil
}

var tracertSample = regexp.MustCompile(`[0-9]+|\*`)

// tracert -d emits three ICMP samples per TTL. Read only the numeric columns
// and stars so localized Windows messages and time units do not affect parsing.
// Sub-millisecond replies ("<1") are conservatively rounded up to one ms.
func parseTracert(output []byte) ([]Hop, error) {
	var hops []Hop
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		ttl, err := strconv.Atoi(fields[0])
		if err != nil || ttl < 1 || ttl > 24 {
			continue
		}
		h := Hop{TTL: ttl, Host: "???", Sent: 3}
		if host, err := netip.ParseAddr(fields[len(fields)-1]); err == nil {
			h.Host = host.String()
			fields = fields[:len(fields)-1]
		}
		samples := tracertSample.FindAllString(strings.Join(fields[1:], " "), h.Sent)
		if len(samples) != h.Sent {
			continue
		}
		replies := 0
		for _, sample := range samples {
			if sample == "*" {
				continue
			}
			ms, err := strconv.ParseFloat(sample, 64)
			if err != nil {
				continue
			}
			if replies == 0 || ms < h.Best {
				h.Best = ms
			}
			h.Worst = max(h.Worst, ms)
			h.Last = ms
			h.Avg += ms
			replies++
		}
		if replies > 0 {
			h.Avg /= float64(replies)
		}
		h.Loss = 100 * float64(h.Sent-replies) / float64(h.Sent)
		hops = append(hops, h)
	}
	if len(hops) == 0 {
		return nil, errors.New("tracert 未返回可读的路由数据")
	}
	return hops, nil
}
