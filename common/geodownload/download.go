// Package geodownload installs versioned DB-IP Lite databases. The caller
// decides when to switch the active policy and when old files can be retired.
package geodownload

import (
	"compress/gzip"
	"context"
	"crypto/sha1" // DB-IP publishes a SHA1SUM for the uncompressed MMDB.
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/oschwald/geoip2-golang"
)

// Bind the checksum to the MMDB link within the same download card. CSV has
// its own digest on the same page. Never follow arbitrary links from HTML.
var mmdbCard = regexp.MustCompile(`<dt>\s*SHA1SUM\s*</dt>\s*<dd\s+class=['"]small['"]>\s*([0-9A-Fa-f]{40})\s*</dd>\s*</dl>\s*<div[^>]*>\s*<a\s+href=['"]https://download\.db-ip\.com/free/(dbip-(country|city)-lite-[0-9]{4}-(?:0[1-9]|1[0-2]))\.mmdb\.gz['"]`)

type release struct {
	stem, checksum, dbType  string
	maxCompressed, maxPlain int64
}

func (r release) prefix() string { return r.stem + "-" + r.checksum + "-" }

// Fetch returns an absolute path to a verified, closed MMDB. Progress is in
// compressed bytes during transfer. A total of zero means length unknown.
func Fetch(ctx context.Context, dir, edition string, progress func(stage string, received, total int64)) (string, error) {
	var r release
	switch edition {
	case "country":
		r.dbType, r.maxCompressed, r.maxPlain = "DBIP-Country-Lite", 16<<20, 32<<20
	case "city":
		r.dbType, r.maxCompressed, r.maxPlain = "DBIP-City-Lite", 128<<20, 256<<20
	default:
		return "", errors.New("仅支持 country 或 city 数据库")
	}
	if dir == "" {
		return "", errors.New("未设置数据库保存目录")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if progress == nil {
		progress = func(string, int64, int64) {}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DisableCompression:    true,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()

	progress("获取版本", 0, 0)
	page, err := get(ctx, client, "https://db-ip.com/db/download/ip-to-"+edition+"-lite", 1<<20)
	if err != nil {
		return "", fmt.Errorf("获取 DB-IP 版本失败: %w", err)
	}
	html, err := io.ReadAll(page.Body)
	page.Body.Close()
	if err != nil {
		return "", err
	}
	cards := mmdbCard.FindAllSubmatch(html, 2)
	if len(cards) != 1 || string(cards[0][3]) != edition {
		return "", errors.New("未找到唯一匹配的 DB-IP 官方 MMDB 链接和摘要")
	}
	r.stem, r.checksum = string(cards[0][2]), strings.ToLower(string(cards[0][1]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	progress("校验本地文件", 0, 0)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), r.prefix()) || !strings.HasSuffix(e.Name(), ".mmdb") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if r.reusable(path) {
			progress("就绪", 0, 0)
			return path, nil
		}
	}
	return r.download(ctx, client, dir, progress)
}

// Enforce the limit even on responses without Content-Length.
func get(ctx context.Context, client *http.Client, url string, limit int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		resp.Body.Close()
		return nil, fmt.Errorf("DB-IP 返回异常响应或文件过大 (HTTP %d)", resp.StatusCode)
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, limit)
	return resp, nil
}

func (r release) reusable(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > r.maxPlain {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sum, local := sha1.New(), sha256.New()
	n, err := io.Copy(io.MultiWriter(sum, local), io.LimitReader(f, r.maxPlain+1))
	if err != nil || n > r.maxPlain || fmt.Sprintf("%x", sum.Sum(nil)) != r.checksum {
		return false
	}
	return strings.HasPrefix(filepath.Base(path), r.prefix()+fmt.Sprintf("%x", local.Sum(nil))) && r.validate(path) == nil
}

type transfer struct {
	io.Reader
	received, total int64
	last            time.Time
	progress        func(string, int64, int64)
}

func (t *transfer) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	t.received += int64(n)
	if time.Since(t.last) >= 200*time.Millisecond || err == io.EOF {
		t.last = time.Now()
		t.progress("下载并解压", t.received, t.total)
	}
	return n, err
}

func (r release) download(ctx context.Context, client *http.Client, dir string, progress func(string, int64, int64)) (string, error) {
	progress("下载并解压", 0, 0)
	resp, err := get(ctx, client, "https://download.db-ip.com/free/"+r.stem+".mmdb.gz", r.maxCompressed)
	if err != nil {
		return "", fmt.Errorf("下载 DB-IP 数据库失败: %w", err)
	}
	defer resp.Body.Close()
	body := &transfer{Reader: resp.Body, total: max(0, resp.ContentLength), progress: progress}
	unzipped, err := gzip.NewReader(body)
	if err != nil {
		return "", fmt.Errorf("数据库压缩格式无效: %w", err)
	}
	defer unzipped.Close()
	tmp, err := os.CreateTemp(dir, ".dbip-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	sum, local := sha1.New(), sha256.New()
	// Reading through EOF validates the gzip trailer as well as the MMDB.
	n, err := io.Copy(io.MultiWriter(tmp, sum, local), io.LimitReader(unzipped, r.maxPlain+1))
	if err == nil && n > r.maxPlain {
		err = errors.New("数据库解压后超过大小限制")
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("数据库解压或写入失败: %w", err)
	}
	progress("验证数据库", body.received, body.total)
	if fmt.Sprintf("%x", sum.Sum(nil)) != r.checksum {
		return "", errors.New("数据库与 DB-IP 官方 SHA1SUM 不匹配")
	}
	if err := r.validate(tmp.Name()); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Link atomically without overwriting a live mmap or a damaged older file.
	base := filepath.Join(dir, r.prefix()+fmt.Sprintf("%x", local.Sum(nil)))
	path := base + ".mmdb"
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, os.ErrExist) {
		if r.reusable(path) {
			progress("就绪", body.received, body.total)
			return path, nil
		}
		path = base + "-" + strings.TrimPrefix(filepath.Base(tmp.Name()), ".dbip-") + ".mmdb"
		err = os.Link(tmp.Name(), path)
	}
	if err != nil {
		return "", fmt.Errorf("发布数据库失败: %w", err)
	}
	progress("就绪", body.received, body.total)
	return path, nil
}

func (r release) validate(path string) error {
	db, err := geoip2.Open(path)
	if err != nil {
		return fmt.Errorf("无法读取 MMDB: %w", err)
	}
	defer db.Close()
	m := db.Metadata()
	if m.DatabaseType != r.dbType || m.IPVersion != 6 || m.BinaryFormatMajorVersion != 2 || m.NodeCount == 0 || m.BuildEpoch == 0 {
		return errors.New("DB-IP 数据库类型或元数据不匹配")
	}
	// Local lookups only. No address or user data is sent to DB-IP.
	for _, ip := range []string{"223.5.5.5", "2001:4860:4860::8888"} {
		rec, err := db.Country(net.ParseIP(ip))
		if err != nil || len(rec.Country.IsoCode) != 2 {
			return errors.New("DB-IP 数据库未通过 IPv4 / IPv6 国家查询校验")
		}
	}
	return nil
}
