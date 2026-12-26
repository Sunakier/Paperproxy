package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"time"

	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/geodownload"
)

// policyMu serializes changes to both the filter and the active database.
// Neither network transfers nor waiting for the next check take this lock.
type geoManager struct {
	dir    string
	ctx    context.Context
	cancel context.CancelFunc
	job    geoJob
}

type geoJob struct {
	Busy       bool       `json:"busy"`
	Edition    string     `json:"edition,omitempty"`
	Stage      string     `json:"stage,omitempty"`
	Received   int64      `json:"received,omitempty"`
	Total      int64      `json:"total,omitempty"`
	Error      string     `json:"error,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type geoState struct {
	Database     access.DatabaseInfo `json:"database"`
	Edition      string              `json:"edition,omitempty"`
	Auto         bool                `json:"autoUpdate"`
	Downloadable bool                `json:"downloadable"`
	Job          geoJob              `json:"job"`
}

func (s *Server) initGeo() error {
	s.policies = s.config.PolicyStore
	if s.policies == nil {
		s.policies = &access.PolicyStore{}
		if err := s.policies.Apply(s.ipPolicy, nil); err != nil {
			return err
		}
	}
	if s.ipPolicyPath != "" {
		dir, err := filepath.Abs(filepath.Join(filepath.Dir(s.ipPolicyPath), "geoip"))
		if err != nil {
			return err
		}
		s.geo.dir = dir
	}
	s.geo.ctx, s.geo.cancel = context.WithCancel(context.Background())
	return nil
}

func (s *Server) installPolicyLocked(p access.IPPolicy) error {
	p.GeoIPDatabase = strings.TrimSpace(p.GeoIPDatabase)
	err := s.policies.Apply(p, func() error {
		// Existing embedders can still supply a callback instead of sharing
		// the instance store. The CLI only uses the shared store.
		legacy := s.config.PolicyStore == nil && s.applyIPPolicy != nil
		if legacy {
			if err := s.applyIPPolicy(p); err != nil {
				return err
			}
		}
		if s.ipPolicyPath != "" {
			if err := SaveIPPolicy(s.ipPolicyPath, p); err != nil {
				if legacy {
					return errors.Join(err, s.applyIPPolicy(s.ipPolicy))
				}
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.ipPolicy = p
	}
	return err
}

func (s *Server) managedEdition() string {
	path := s.ipPolicy.GeoIPDatabase
	if s.geo.dir == "" || filepath.Dir(path) != s.geo.dir {
		return ""
	}
	for _, edition := range []string{"country", "city"} {
		if strings.HasPrefix(filepath.Base(path), "dbip-"+edition+"-lite-") && filepath.Ext(path) == ".mmdb" {
			return edition
		}
	}
	return ""
}

func (s *Server) geoStatus() geoState {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	db := s.policies.Info()
	if db.Path == "" {
		db.Path = s.ipPolicy.GeoIPDatabase
	}
	return geoState{Database: db, Edition: s.managedEdition(), Auto: s.ipPolicy.GeoIPAutoUpdate, Downloadable: s.geo.dir != "", Job: s.geo.job}
}

func (s *Server) geoAuth(w http.ResponseWriter, r *http.Request, method string) bool {
	if !s.requireAuth(w, r) {
		return false
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return false
	}
	return true
}

func (s *Server) handleGeoIP(w http.ResponseWriter, r *http.Request) {
	if s.geoAuth(w, r, http.MethodGet) {
		writeJSON(w, http.StatusOK, s.geoStatus())
	}
}

func (s *Server) handleGeoUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.geoAuth(w, r, http.MethodPost) {
		return
	}
	var input struct {
		Edition string `json:"edition"`
	}
	if !decodeAdminRequest(w, r, &input) {
		return
	}
	if input.Edition == "" {
		input.Edition = "country"
	}
	if input.Edition != "country" && input.Edition != "city" {
		writeError(w, http.StatusBadRequest, "只支持国家库和城市库")
		return
	}
	if err := s.startGeoUpdate(input.Edition, false); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.geoStatus())
}

func (s *Server) startGeoUpdate(edition string, scheduled bool) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if s.geo.dir == "" {
		return errors.New("未配置 GeoIP 存储目录")
	}
	if s.geo.job.Busy {
		return errors.New("GeoIP 更新正在进行中")
	}
	previous := s.ipPolicy.GeoIPDatabase
	if scheduled {
		edition = s.managedEdition()
		if !s.ipPolicy.GeoIPAutoUpdate || edition == "" {
			return nil
		}
		prefix := "dbip-" + edition + "-lite-" + time.Now().UTC().Format("2006-01") + "-"
		if s.policies.Info().Available && strings.HasPrefix(filepath.Base(previous), prefix) {
			return nil
		}
	}
	s.geo.job = geoJob{Busy: true, Edition: edition, Stage: "准备下载"}
	go s.fetchGeo(edition, previous, scheduled)
	return nil
}

func (s *Server) fetchGeo(edition, previous string, scheduled bool) {
	ctx, cancel := context.WithTimeout(s.geo.ctx, 15*time.Minute)
	defer cancel()
	path, err := geodownload.Fetch(ctx, s.geo.dir, edition, func(stage string, n, total int64) {
		s.policyMu.Lock()
		s.geo.job.Stage, s.geo.job.Received, s.geo.job.Total = stage, n, total
		s.policyMu.Unlock()
	})
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	// Preserve rule edits made during the download, and never overwrite
	// a newly selected local database or re-enable a canceled schedule.
	policy := s.ipPolicy
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && (policy.GeoIPDatabase != previous || scheduled && !policy.GeoIPAutoUpdate) {
		err = errors.New("更新期间设置已改变，已保留当前数据库")
	}
	unchanged := previous == path && s.policies.Info().Available
	if err == nil && !unchanged {
		policy.GeoIPDatabase = path
		err = s.installPolicyLocked(policy)
	}
	now := time.Now().UTC()
	s.geo.job.Busy = false
	s.geo.job.FinishedAt = &now
	switch {
	case err != nil:
		s.geo.job.Stage = "更新失败"
		s.geo.job.Error = err.Error()
	case unchanged:
		s.geo.job.Stage = "已是最新版本"
	default:
		s.geo.job.Stage = "已更新并启用"
	}
}

func (s *Server) geoSchedule() {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-s.geo.ctx.Done():
			return
		case <-timer.C:
			_ = s.startGeoUpdate("", true)
			timer.Reset(24 * time.Hour)
		}
	}
}

func (s *Server) handleGeoAuto(w http.ResponseWriter, r *http.Request) {
	if !s.geoAuth(w, r, http.MethodPut) {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeAdminRequest(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		writeError(w, http.StatusBadRequest, "请选择是否自动更新")
		return
	}
	s.policyMu.Lock()
	if *in.Enabled && s.managedEdition() == "" {
		s.policyMu.Unlock()
		writeError(w, http.StatusBadRequest, "请先下载 DB-IP 数据库")
		return
	}
	next := s.ipPolicy
	next.GeoIPAutoUpdate = *in.Enabled
	err := SaveIPPolicy(s.ipPolicyPath, next)
	if err == nil {
		s.ipPolicy = next
	}
	s.policyMu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.geoStatus())
}

func (s *Server) handleGeoLocal(w http.ResponseWriter, r *http.Request) {
	if !s.geoAuth(w, r, http.MethodPut) {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if !decodeAdminRequest(w, r, &input) {
		return
	}
	input.Path = strings.TrimSpace(input.Path)
	if input.Path == "" || !strings.EqualFold(filepath.Ext(input.Path), ".mmdb") {
		writeError(w, http.StatusBadRequest, "请填写服务器上的 .mmdb 文件路径")
		return
	}
	s.policyMu.Lock()
	p := s.ipPolicy
	p.GeoIPDatabase, p.GeoIPAutoUpdate = input.Path, false
	err := s.installPolicyLocked(p)
	if err == nil && !s.geo.job.Busy {
		s.geo.job = geoJob{Stage: "已载入本地数据库"}
	}
	s.policyMu.Unlock()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.geoStatus())
}

func (s *Server) handleGeoLookup(w http.ResponseWriter, r *http.Request) {
	if !s.geoAuth(w, r, http.MethodPost) {
		return
	}
	var in struct {
		IP  string   `json:"ip"`
		IPs []string `json:"ips"`
	}
	if !decodeAdminRequest(w, r, &in) {
		return
	}
	if in.IP != "" && in.IPs == nil {
		result, err := s.policies.Lookup(strings.TrimSpace(in.IP))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if in.IP != "" || len(in.IPs) == 0 || len(in.IPs) > 64 {
		writeError(w, http.StatusBadRequest, "请提供一个 IP 或最多 64 个地址")
		return
	}
	results := map[string]access.GeoInfo{}
	for i, ip := range in.IPs {
		ip = strings.TrimSpace(ip)
		if _, ok := results[ip]; ok {
			continue
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil || addr.Zone() != "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 个地址格式有误", i+1))
			return
		}
		result, err := s.policies.Lookup(ip)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		results[ip] = result
	}
	writeJSON(w, http.StatusOK, results)
}
