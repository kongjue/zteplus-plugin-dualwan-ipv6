package applet

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"slices"
	"strings"
)

//go:embed web/*
var webFS embed.FS

type DeviceView struct {
	MAC              string  `json:"mac"`
	IP               string  `json:"ip"`
	Name             string  `json:"name"`
	Online           bool    `json:"online"`
	Interface        string  `json:"interface"`
	Policy           string  `json:"policy"` // "auto" | "wan1" | "wan2"
	IsCustomMAC      bool    `json:"is_custom_mac"`
	StockBoundWan2   bool    `json:"stock_bound_wan2"`
	OverriddenByWan1 bool    `json:"overridden_by_wan1"`
	EffectiveEgress  string  `json:"effective_egress"` // "wan1" | "wan2"
	MangleCounter    Counter `json:"mangle_counter"`
}

type StateResponse struct {
	Config  Config       `json:"config"`
	Sync    SyncSnapshot `json:"sync"`
	Devices []DeviceView `json:"devices"`
}

type Server struct {
	engine *Engine
	host   *HostBridge
	mux    *http.ServeMux
}

func NewServer(engine *Engine, host *HostBridge) *Server {
	s := &Server{
		engine: engine,
		host:   host,
		mux:    http.NewServeMux(),
	}
	sub, _ := fs.Sub(webFS, "web")
	fileServer := http.FileServer(http.FS(sub))

	s.mux.HandleFunc("/api/health", s.handleHealth)
	s.mux.HandleFunc("/api/state", s.handleState)
	s.mux.HandleFunc("/api/config", s.handleConfig)
	s.mux.HandleFunc("/api/pause", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		var req struct{ Pause *bool }
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&req) != nil || req.Pause == nil {
			w.WriteHeader(400)
			return
		}
		if err := engine.pause(r.Context(), *req.Pause); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, s.buildState(r.Context(), false))
	})
	s.mux.HandleFunc("/api/trial", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		var req struct {
			Keep    bool
			Pending int64
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		engine.mu.Lock()
		if req.Pending == 0 || req.Pending != engine.snap.Manager.Pending {
			engine.mu.Unlock()
			w.WriteHeader(409)
			return
		}
		err := engine.finishLocked(req.Keep)
		engine.mu.Unlock()
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, s.buildState(r.Context(), false))
	})
	s.mux.HandleFunc("/api/sync", s.handleSync)
	s.mux.HandleFunc("/api/diagnostics", s.handleDiagnostics)
	s.mux.Handle("/", fileServer)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) buildState(ctx context.Context, refresh bool) StateResponse {
	var snap SyncSnapshot
	if refresh {
		snap = s.engine.Sync(ctx)
	} else {
		snap = s.engine.Snapshot()
		if snap.LastSyncAt == "" {
			snap = s.engine.Sync(ctx)
		}
	}
	cfg := s.engine.Config()
	hostDevs := s.host.FetchDevices(ctx, snap.MockMode)
	devs := mergeDeviceViews(hostDevs, cfg, snap)
	return StateResponse{
		Config:  cfg,
		Sync:    snap,
		Devices: devs,
	}
}

func mergeDeviceViews(hostDevs []HostDevice, cfg Config, snap SyncSnapshot) []DeviceView {
	w1Set := make(map[string]bool, len(cfg.Wan1Devices))
	for _, m := range cfg.Wan1Devices {
		w1Set[m] = true
	}
	w2Set := make(map[string]bool, len(cfg.Wan2Devices))
	for _, m := range cfg.Wan2Devices {
		w2Set[m] = true
	}
	extraSet := make(map[string]bool, len(cfg.ExtraWan2Macs))
	for _, m := range cfg.ExtraWan2Macs {
		extraSet[m] = true
	}
	stockSet := make(map[string]bool, len(snap.StockWan2Macs))
	for _, m := range snap.StockWan2Macs {
		stockSet[m] = true
	}
	effW2Set := make(map[string]bool, len(snap.EffectiveWan2Macs))
	for _, m := range snap.EffectiveWan2Macs {
		effW2Set[m] = true
	}
	overSet := make(map[string]bool, len(snap.OverriddenMacs))
	for _, m := range snap.OverriddenMacs {
		overSet[m] = true
	}

	byMac := map[string]*DeviceView{}
	for _, d := range hostDevs {
		mac, ok := NormalizeMAC(d.MAC)
		if !ok {
			continue
		}
		name := strings.TrimSpace(d.Alias)
		if name == "" {
			name = strings.TrimSpace(d.Hostname)
		}
		if name == "" {
			name = strings.TrimSpace(d.IP)
		}
		if name == "" {
			name = mac
		}
		byMac[mac] = &DeviceView{
			MAC:       mac,
			IP:        d.IP,
			Name:      name,
			Online:    d.Online,
			Interface: d.Interface,
		}
	}

	ensureEntry := func(mac string, isCustom bool) *DeviceView {
		if v, ok := byMac[mac]; ok {
			if isCustom {
				v.IsCustomMAC = true
			}
			return v
		}
		ip := snap.StockWan2IPByMac[mac]
		name := ip
		if name == "" {
			name = "自定义 MAC 设备"
		}
		v := &DeviceView{
			MAC:         mac,
			IP:          ip,
			Name:        name,
			Online:      ip != "",
			IsCustomMAC: isCustom,
		}
		byMac[mac] = v
		return v
	}

	for m := range cfg.Manager.V4 {
		ensureEntry(m, false)
	}
	for _, m := range cfg.Manager.Deny6 {
		ensureEntry(m, false)
	}
	for m := range w1Set {
		ensureEntry(m, false)
	}
	for m := range w2Set {
		ensureEntry(m, false)
	}
	for m := range extraSet {
		ensureEntry(m, true)
	}
	for m := range stockSet {
		ensureEntry(m, false)
	}

	out := make([]DeviceView, 0, len(byMac))
	for mac, v := range byMac {
		switch {
		case slices.Contains(cfg.Manager.Deny6, mac):
			v.Policy = "block"
		case w1Set[mac]:
			v.Policy = "wan1"
		case w2Set[mac] || extraSet[mac]:
			v.Policy = "wan2"
		default:
			v.Policy = "auto"
		}
		v.StockBoundWan2 = stockSet[mac]
		v.OverriddenByWan1 = overSet[mac]
		if effW2Set[mac] {
			v.EffectiveEgress = "wan2"
		} else {
			v.EffectiveEgress = "wan1"
		}
		if cfg.Manager.Mode == "port" {
			v.EffectiveEgress = "port"
		}
		if cfg.Manager.Mode == "balance" || cfg.Manager.Mode == "device" {
			v.EffectiveEgress = "wan1"
			if !snap.Manager.Links[2].Ready {
				v.EffectiveEgress = "block"
				if cfg.Manager.Failover && snap.Manager.Links[3].Ready {
					v.EffectiveEgress = "wan2"
				}
			}
		}
		if x := snap.Manager.Routes[1][mac]; x != "" {
			v.EffectiveEgress = x
		}
		v.MangleCounter = snap.MacCounters[mac]
		out = append(out, *v)
	}

	// Sort: active WAN2 / manual policies first, then online devices, then IP/name.
	rank := func(d DeviceView) int {
		if d.Policy == "wan2" {
			return 0
		}
		if d.Policy == "wan1" {
			return 1
		}
		if d.StockBoundWan2 {
			return 2
		}
		if d.Online {
			return 3
		}
		return 4
	}
	slices.SortFunc(out, func(a, b DeviceView) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a.MangleCounter.Packets != b.MangleCounter.Packets {
			if a.MangleCounter.Packets > b.MangleCounter.Packets {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name+"|"+a.MAC, b.Name+"|"+b.MAC)
	})
	return out
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	writeJSON(w, http.StatusOK, s.buildState(r.Context(), refresh))
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.engine.Config())
	case http.MethodPut, http.MethodPost:
		var next Config
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&next); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的 JSON 请求体"})
			return
		}
		snap, err := s.engine.UpdateConfig(r.Context(), next)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		go s.host.ReportSummary(context.Background(), snap)
		writeJSON(w, http.StatusOK, s.buildState(r.Context(), false))
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	state := s.buildState(r.Context(), true)
	go s.host.ReportSummary(context.Background(), state.Sync)
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text": s.engine.Diagnostics(r.Context()),
	})
}
