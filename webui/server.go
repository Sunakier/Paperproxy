package webui

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/stats"
)

type ServerConfig struct {
	PolicyStore   *access.PolicyStore
	Lines         LineController
	Listen        string
	Token         string
	Reload        func() bool
	ApplyUUIDs    func([]string) error
	ApplyUserData func([]string, []string) error
	IPPolicy      access.IPPolicy
	IPPolicyPath  string
	ApplyIPPolicy func(access.IPPolicy) error
}

type Server struct {
	geo           geoManager
	policies      *access.PolicyStore
	policyMu      sync.Mutex
	config        ServerConfig
	users         *UserStore
	statistics    *stats.Collector
	applyUsers    func([]string) error
	applyUUIDs    func([]string) error
	applyUserData func([]string, []string) error
	ipPolicy      access.IPPolicy
	ipPolicyPath  string
	applyIPPolicy func(access.IPPolicy) error
	httpServer    *http.Server
	listener      net.Listener
}

func NewServer(config ServerConfig, users *UserStore, statistics *stats.Collector, applyUsers func([]string) error) (*Server, error) {
	if users == nil {
		return nil, errors.New("webui user store is nil")
	}
	if statistics == nil {
		return nil, errors.New("webui stats collector is nil")
	}
	if len([]byte(config.Token)) < 16 {
		return nil, errors.New("webui token must contain at least 16 bytes")
	}
	if err := access.ValidateIPPolicy(config.IPPolicy); err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.Listen) == "" {
		config.Listen = "127.0.0.1:8080"
	}
	server := &Server{
		config:        config,
		users:         users,
		statistics:    statistics,
		applyUsers:    applyUsers,
		applyUUIDs:    config.ApplyUUIDs,
		applyUserData: config.ApplyUserData,
		ipPolicy:      config.IPPolicy,
		ipPolicyPath:  config.IPPolicyPath,
		applyIPPolicy: config.ApplyIPPolicy,
	}
	if err := server.initGeo(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/geoip", server.handleGeoIP)
	mux.HandleFunc("/api/geoip/update", server.handleGeoUpdate)
	mux.HandleFunc("/api/geoip/lookup", server.handleGeoLookup)
	mux.HandleFunc("/api/geoip/local", server.handleGeoLocal)
	mux.HandleFunc("/api/geoip/auto", server.handleGeoAuto)
	registerPanelAssets(mux)
	mux.HandleFunc("/api/lines", server.handleLines)
	mux.HandleFunc("/api/lines/dns", server.handleDiagnostics)
	mux.HandleFunc("/api/lines/probe", server.handleDiagnostics)
	mux.HandleFunc("/api/lines/mtr", server.handleDiagnostics)
	mux.HandleFunc("/", server.handleIndex)
	mux.HandleFunc("/api/health", server.handleHealth)
	mux.HandleFunc("/api/users", server.handleUsers)
	mux.HandleFunc("/api/users/", server.handleUser)
	mux.HandleFunc("/api/stats", server.handleStats)
	mux.HandleFunc("/api/stats/stream", server.handleStatsStream)
	mux.HandleFunc("/api/records", server.handleRecords)
	mux.HandleFunc("/api/reload", server.handleReload)
	mux.HandleFunc("/api/access", server.handleAccess)
	server.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return server, nil
}

func (s *Server) Start() error {
	listener, err := net.Listen("tcp", s.config.Listen)
	if err != nil {
		return err
	}
	s.listener = listener
	defer s.geo.cancel()
	if s.geo.dir != "" {
		go s.geoSchedule()
	}
	return s.httpServer.Serve(listener)
}

func (s *Server) Addr() net.Addr {
	if s == nil || s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

func (s *Server) Close() error {
	if s == nil || s.httpServer == nil {
		return nil
	}
	s.geo.cancel()
	err := s.httpServer.Close()
	if s.config.PolicyStore == nil {
		_ = s.policies.Close()
	}
	return err
}

func (s *Server) handleIndex(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/" {
		http.NotFound(writer, request)
		return
	}
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = writer.Write(indexHTML)
}

func (s *Server) handleHealth(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().UTC()})
}

func (s *Server) handleUsers(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	switch request.Method {
	case http.MethodGet:
		writeJSON(writer, http.StatusOK, s.users.List())
	case http.MethodPost:
		var body struct {
			Username string `json:"username"`
			Enabled  *bool  `json:"enabled"`
		}
		if !decodeJSON(request, &body) {
			writeError(writer, http.StatusBadRequest, "invalid JSON body")
			return
		}
		enabled := true
		if body.Enabled != nil {
			enabled = *body.Enabled
		}
		user, err := s.users.Create(body.Username, enabled)
		if err != nil {
			writeError(writer, http.StatusConflict, err.Error())
			return
		}
		if err = s.syncUsers(); err != nil {
			_ = s.users.Delete(user.ID)
			writeError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(writer, http.StatusCreated, user)
	default:
		writer.Header().Set("Allow", "GET, POST")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleUser(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	id := strings.TrimPrefix(request.URL.Path, "/api/users/")
	if id == "" || strings.Contains(id, "/") {
		writeError(writer, http.StatusBadRequest, "invalid user id")
		return
	}
	switch request.Method {
	case http.MethodPatch:
		var body struct {
			Username *string `json:"username"`
			Enabled  *bool   `json:"enabled"`
		}
		if !decodeJSON(request, &body) {
			writeError(writer, http.StatusBadRequest, "invalid JSON body")
			return
		}
		user, err := s.users.Update(id, body.Username, body.Enabled)
		if errors.Is(err, os.ErrNotExist) {
			writeError(writer, http.StatusNotFound, "user not found")
			return
		}
		if err != nil {
			writeError(writer, http.StatusConflict, err.Error())
			return
		}
		if err = s.syncUsers(); err != nil {
			writeError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(writer, http.StatusOK, user)
	case http.MethodDelete:
		if err := s.users.Delete(id); errors.Is(err, os.ErrNotExist) {
			writeError(writer, http.StatusNotFound, "user not found")
			return
		} else if err != nil {
			writeError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		if err := s.syncUsers(); err != nil {
			writeError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	default:
		writer.Header().Set("Allow", "PATCH, DELETE")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleStats(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", "GET")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(writer, http.StatusOK, s.statistics.SnapshotWithRecords(request.URL.Query().Get("view") != "active"))
}

func (s *Server) handleStatsStream(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		data, err := json.Marshal(s.statistics.Snapshot())
		if err != nil {
			return
		}
		if _, err = writer.Write(append([]byte("data: "), append(data, '\n', '\n')...)); err != nil {
			return
		}
		flusher.Flush()
		select {
		case <-request.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) handleRecords(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", "GET")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	limit := 100
	if rawLimit := request.URL.Query().Get("limit"); rawLimit != "" {
		if value, err := strconv.Atoi(rawLimit); err == nil {
			limit = value
		}
	}
	writeJSON(writer, http.StatusOK, s.statistics.Records(limit))
}

func (s *Server) handleReload(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", "POST")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.config.Reload == nil {
		writeError(writer, http.StatusNotImplemented, "configuration reload is disabled")
		return
	}
	if !s.config.Reload() {
		writeError(writer, http.StatusConflict, "a configuration reload is already pending")
		return
	}
	writeJSON(writer, http.StatusAccepted, map[string]string{"status": "reload requested"})
}

func (s *Server) handleAccess(writer http.ResponseWriter, request *http.Request) {
	if !s.requireAuth(writer, request) {
		return
	}
	switch request.Method {
	case http.MethodGet:
		s.policyMu.Lock()
		policy := s.ipPolicy
		s.policyMu.Unlock()
		writeJSON(writer, http.StatusOK, policy)
	case http.MethodPut:
		var policy access.IPPolicy
		if !decodeJSON(request, &policy) {
			writeError(writer, http.StatusBadRequest, "invalid JSON body")
			return
		}
		s.policyMu.Lock()
		// A filter draft can remain open while a new database is downloaded.
		// An omitted path keeps the live database even when filtering is off.
		if strings.TrimSpace(policy.GeoIPDatabase) == "" && (s.policies.Info().Available || len(policy.AllowCountries)+len(policy.BlockCountries) > 0) {
			policy.GeoIPDatabase = s.ipPolicy.GeoIPDatabase
		}
		policy.GeoIPAutoUpdate = policy.GeoIPDatabase == s.ipPolicy.GeoIPDatabase && s.ipPolicy.GeoIPAutoUpdate
		err := s.installPolicyLocked(policy)
		s.policyMu.Unlock()
		if err != nil {
			writeError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(writer, http.StatusOK, policy)
	default:
		writer.Header().Set("Allow", "GET, PUT")
		writeError(writer, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) syncUsers() error {
	users := s.users.List()
	names := make([]string, 0, len(users))
	uuids := make([]string, 0, len(users))
	for _, user := range users {
		if user.Enabled {
			names = append(names, user.Username)
			uuids = append(uuids, user.UUID)
		}
	}
	if s.applyUserData != nil {
		return s.applyUserData(names, uuids)
	}
	if s.applyUsers != nil {
		if err := s.applyUsers(names); err != nil {
			return err
		}
	}
	if s.applyUUIDs != nil {
		return s.applyUUIDs(uuids)
	}
	return nil
}

func (s *Server) requireAuth(writer http.ResponseWriter, request *http.Request) bool {
	token := strings.TrimSpace(request.Header.Get("Authorization"))
	if strings.HasPrefix(token, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(token, "Bearer "))
	}

	if subtle.ConstantTimeCompare([]byte(token), []byte(s.config.Token)) == 1 {
		return true
	}
	writer.Header().Set("WWW-Authenticate", "Bearer")
	writeError(writer, http.StatusUnauthorized, "authentication required")
	return false
}

func decodeJSON(request *http.Request, target any) bool {
	decoder := json.NewDecoder(io.LimitReader(request.Body, 1<<20))
	return decoder.Decode(target) == nil
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func writeError(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, map[string]string{"error": message})
}
