package applet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	chainMangle = "ZTEPLUS_PLUG_DW6_M"
	chainNat    = "ZTEPLUS_PLUG_DW6_N"
	chainFilter = "ZTEPLUS_PLUG_DW6_F"
)

type WANInfo struct {
	WAN1Iface     string `json:"wan1_iface"`
	WAN1Mark      string `json:"wan1_mark"`
	WAN1Table     string `json:"wan1_table"`
	WAN2Iface     string `json:"wan2_iface"`
	WAN2Mark      string `json:"wan2_mark"`
	WAN2Table     string `json:"wan2_table"`
	WAN2IPv6Addr  string `json:"wan2_ipv6_addr"`
	WAN2HasRoute  bool   `json:"wan2_has_route"`
	Detected      bool   `json:"detected"`
	DetectMessage string `json:"detect_message,omitempty"`
}

type Counter struct {
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

type SyncSnapshot struct {
	Manager            Status             `json:"manager"`
	OK                 bool               `json:"ok"`
	MockMode           bool               `json:"mock_mode"`
	Error              string             `json:"error,omitempty"`
	LastSyncAt         string             `json:"last_sync_at"`
	WAN                WANInfo            `json:"wan"`
	StockWan2Macs      []string           `json:"stock_wan2_macs"`
	StockWan2IPByMac   map[string]string  `json:"stock_wan2_ip_by_mac"`
	OverriddenMacs     []string           `json:"overridden_macs"`
	EffectiveWan2Macs  []string           `json:"effective_wan2_macs"`
	EffectiveWan1Macs  []string           `json:"effective_wan1_macs"`
	MacCounters        map[string]Counter `json:"mac_counters"`
	TotalMangle        Counter            `json:"total_mangle"`
	NatDW6             Counter            `json:"nat_dw6"`
	NatStock           Counter            `json:"nat_stock"`
	FilterDrop         Counter            `json:"filter_drop"`
	FilterActive       bool               `json:"filter_active"`
	V6BugRuleCount     int                `json:"v6_bug_rule_count"`
	TotalBugCleaned    int                `json:"total_bug_cleaned"`
	LastBugCleanedAt   string             `json:"last_bug_cleaned_at,omitempty"`
	ActiveRulesApplied bool               `json:"active_rules_applied"`
}

type Engine struct {
	monitor      switchMonitor
	pauseUntil   time.Time
	previous     *Config
	deadline     time.Time
	fps          map[string]string
	lastWAN      [2]WANInfo
	mu           sync.Mutex
	dataDir      string
	runtimeDir   string
	legacyCfgDir string
	mockMode     bool

	cfg             Config
	lastFP          string
	prevWan2Iface   string
	prevWan2Mark    string
	prevStrictULA   string
	totalBugCleaned int
	lastBugCleanAt  string
	snap            SyncSnapshot
}

func NewEngine(dataDir, runtimeDir, legacyCfgDir string, mockMode bool) (*Engine, error) {
	if !mockMode && runtime.GOOS != "linux" {
		mockMode = true
	}
	cfg, err := LoadConfig(dataDir, legacyCfgDir)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		dataDir:      dataDir,
		runtimeDir:   runtimeDir,
		legacyCfgDir: legacyCfgDir,
		mockMode:     mockMode,
		cfg:          cfg,
		snap: SyncSnapshot{
			MockMode:         mockMode,
			StockWan2IPByMac: map[string]string{},
			MacCounters:      map[string]Counter{},
		},
	}
	return e, nil
}

func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneConfig(e.cfg)
}

func cloneConfig(c Config) Config {
	out := c
	out.Manager.V4 = maps.Clone(c.Manager.V4)
	out.Manager.Ports = slices.Clone(c.Manager.Ports)
	out.Manager.Deny6 = slices.Clone(c.Manager.Deny6)
	out.Wan1Devices = slices.Clone(c.Wan1Devices)
	out.Wan2Devices = slices.Clone(c.Wan2Devices)
	out.ExtraWan2Macs = slices.Clone(c.ExtraWan2Macs)
	return out
}

func (e *Engine) Snapshot() SyncSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneSnapshot(e.snap)
}

func cloneSnapshot(s SyncSnapshot) SyncSnapshot {
	out := s
	out.Manager.Rules.BoundIPs = slices.Clone(s.Manager.Rules.BoundIPs)
	out.Manager.Rules.BoundPorts = slices.Clone(s.Manager.Rules.BoundPorts)
	for i, m := range s.Manager.Rules.PortRoutes {
		out.Manager.Rules.PortRoutes[i] = maps.Clone(m)
	}
	out.Manager.Changes = slices.Clone(s.Manager.Changes)
	for i, m := range s.Manager.Routes {
		out.Manager.Routes[i] = maps.Clone(m)
	}
	out.StockWan2Macs = slices.Clone(s.StockWan2Macs)
	out.OverriddenMacs = slices.Clone(s.OverriddenMacs)
	out.EffectiveWan2Macs = slices.Clone(s.EffectiveWan2Macs)
	out.EffectiveWan1Macs = slices.Clone(s.EffectiveWan1Macs)
	out.StockWan2IPByMac = make(map[string]string, len(s.StockWan2IPByMac))
	for k, v := range s.StockWan2IPByMac {
		out.StockWan2IPByMac[k] = v
	}
	out.MacCounters = make(map[string]Counter, len(s.MacCounters))
	for k, v := range s.MacCounters {
		out.MacCounters[k] = v
	}
	return out
}

func (e *Engine) UpdateConfig(ctx context.Context, next Config) (SyncSnapshot, error) {
	if err := next.ValidateAndNormalize(); err != nil {
		return SyncSnapshot{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.pauseUntil.IsZero() {
		return SyncSnapshot{}, fmt.Errorf("请先恢复 WAN2 出站")
	}
	if e.previous != nil {
		return SyncSnapshot{}, fmt.Errorf("请先确认或撤回上次变更")
	}
	old := cloneConfig(e.cfg)
	e.cfg = cloneConfig(next)
	e.lastFP = ""
	result := e.reconcile(ctx)
	if !result.OK {
		e.cfg = old
		e.lastFP = ""
		restored := e.reconcile(context.Background())
		if !restored.OK {
			return restored, fmt.Errorf("%s，恢复后仍异常：%s", result.Error, restored.Error)
		}
		return restored, fmt.Errorf("%s，已撤回", result.Error)
	}
	e.previous = &old
	e.deadline = time.Now().Add(90 * time.Second)
	e.snap.Manager.Pending = e.deadline.Unix()
	time.AfterFunc(90*time.Second, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.previous == &old {
			_ = e.finishLocked(false)
		}
	})
	return cloneSnapshot(e.snap), nil
}
func (e *Engine) Sync(ctx context.Context) SyncSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reconcile(ctx)
}

func (e *Engine) syncMockLocked() SyncSnapshot {
	stockMap := map[string]string{
		"02:00:00:00:02:49": "192.168.5.249",
		"02:00:00:00:02:47": "192.168.5.247",
	}
	stockMacs := []string{"02:00:00:00:02:47", "02:00:00:00:02:49"}
	effW1, effW2, overridden := computeEffectiveMacs(e.cfg, stockMacs)
	counters := make(map[string]Counter, len(effW2))
	var total Counter
	for i, m := range effW2 {
		c := Counter{Packets: uint64(640 * (i + 1)), Bytes: uint64(218000 * (i + 1))}
		counters[m] = c
		total.Packets += c.Packets
		total.Bytes += c.Bytes
	}
	wan2If := "nbif1"
	if e.cfg.Wan2IfaceOverride != "" {
		wan2If = e.cfg.Wan2IfaceOverride
	}
	e.snap = SyncSnapshot{
		OK:         true,
		MockMode:   true,
		LastSyncAt: time.Now().Format(time.RFC3339),
		WAN: WANInfo{
			WAN1Iface:    "ppp0",
			WAN1Mark:     "0x2",
			WAN1Table:    "table.DEV.IP.IF2",
			WAN2Iface:    wan2If,
			WAN2Mark:     "0x3",
			WAN2Table:    "table.DEV.IP.IF3",
			WAN2IPv6Addr: "2001:db8:2::1",
			WAN2HasRoute: true,
			Detected:     true,
		},
		StockWan2Macs:      stockMacs,
		StockWan2IPByMac:   stockMap,
		OverriddenMacs:     overridden,
		EffectiveWan2Macs:  effW2,
		EffectiveWan1Macs:  effW1,
		MacCounters:        counters,
		TotalMangle:        total,
		NatDW6:             Counter{Packets: 42, Bytes: 12800},
		NatStock:           Counter{Packets: 1280, Bytes: 368000},
		FilterActive:       e.cfg.StrictULA != "",
		V6BugRuleCount:     0,
		TotalBugCleaned:    e.totalBugCleaned,
		LastBugCleanedAt:   e.lastBugCleanAt,
		ActiveRulesApplied: true,
	}
	return cloneSnapshot(e.snap)
}

func computeEffectiveMacs(cfg Config, stockWan2 []string) (effW1, effW2, overridden []string) {
	w1Set := make(map[string]bool, len(cfg.Wan1Devices))
	for _, m := range cfg.Wan1Devices {
		w1Set[m] = true
		effW1 = append(effW1, m)
	}
	slices.Sort(effW1)

	w2Set := make(map[string]bool)
	for _, m := range cfg.Wan2Devices {
		if !w1Set[m] {
			w2Set[m] = true
		}
	}
	for _, m := range cfg.ExtraWan2Macs {
		if !w1Set[m] {
			w2Set[m] = true
		}
	}
	if cfg.FollowStockBind && (cfg.Manager.Mode == "" || cfg.Manager.Mode == "stock") {
		for _, m := range stockWan2 {
			if w1Set[m] {
				overridden = append(overridden, m)
				continue
			}
			w2Set[m] = true
		}
	}
	for _, m := range cfg.Manager.Deny6 {
		delete(w2Set, m)
	}
	for m := range w2Set {
		effW2 = append(effW2, m)
	}
	slices.Sort(effW2)
	slices.Sort(overridden)
	return effW1, effW2, overridden
}

func (e *Engine) syncLinuxLocked(ctx context.Context, wan WANInfo, err error) SyncSnapshot {
	nowStr := time.Now().Format(time.RFC3339)
	snap := SyncSnapshot{
		MockMode:         false,
		LastSyncAt:       nowStr,
		StockWan2IPByMac: map[string]string{},
		MacCounters:      map[string]Counter{},
		TotalBugCleaned:  e.totalBugCleaned,
		LastBugCleanedAt: e.lastBugCleanAt,
	}

	failSnap := func(msg string) SyncSnapshot {
		snap.OK = false
		snap.Error = msg
		e.snap = snap
		return cloneSnapshot(snap)
	}

	// Verify IPv6 forwarding is enabled (read-only check; never modify global forwarding).
	fwd, readErr := os.ReadFile("/proc/sys/net/ipv6/conf/all/forwarding")
	if readErr != nil || strings.TrimSpace(string(fwd)) != "1" {
		return failSnap("系统 IPv6 转发未开启")
	}

	snap.WAN = wan
	if err != nil {
		return failSnap(err.Error())
	}

	// Check WAN2 global IPv6 address and default route.
	wan.WAN2IPv6Addr = detectWAN2GlobalIPv6(ctx, wan.WAN2Iface)
	wan.WAN2HasRoute = checkWAN2DefaultRoute(ctx, wan.WAN2Table, wan.WAN2Iface)
	snap.WAN = wan
	if wan.WAN2IPv6Addr == "" {
		return failSnap(fmt.Sprintf("WAN2(%s) 当前无公网 IPv6 地址", wan.WAN2Iface))
	}
	if !wan.WAN2HasRoute {
		return failSnap(fmt.Sprintf("WAN2(%s) 路由表 %s 无默认 IPv6 路由", wan.WAN2Iface, wan.WAN2Table))
	}

	// Step 1: Clean stock SR1010 unconditional bare MARK bug in V6LanBindWan.
	cleanedNow := 0
	if e.cfg.CleanV6Bug {
		cleanedNow = cleanStockV6Bug(ctx, wan.WAN2Mark)
		if cleanedNow > 0 {
			e.totalBugCleaned += cleanedNow
			e.lastBugCleanAt = nowStr
			snap.TotalBugCleaned = e.totalBugCleaned
			snap.LastBugCleanedAt = e.lastBugCleanAt
			fmt.Printf("dualwan-ipv6: 已自动清理 %d 条原厂 V6LanBindWan 无条件误打标规则\n", cleanedNow)
		}
	}
	snap.V6BugRuleCount = countStockV6BugRules(ctx, wan.WAN2Mark)

	// Step 2: Inspect stock IPv4 device binding (`V4PolicyRoute` -> `/proc/net/arp`).
	stockMacs, stockIPByMac := detectStockWan2Bindings(ctx, wan.WAN2Mark)
	snap.StockWan2Macs = stockMacs
	snap.StockWan2IPByMac = stockIPByMac

	effW1, effW2, overridden := computeEffectiveMacs(e.cfg, stockMacs)
	snap.EffectiveWan1Macs = effW1
	snap.EffectiveWan2Macs = effW2
	snap.OverriddenMacs = overridden

	// Compute desired fingerprint and check hooks.
	desiredFP := fmt.Sprintf("v2|w1=%s:%s|w2=%s:%s|wan1=%s|wan2=%s|ula=%s",
		wan.WAN1Iface, wan.WAN1Mark, wan.WAN2Iface, wan.WAN2Mark,
		strings.Join(effW1, ","), strings.Join(effW2, ","), e.cfg.StrictULA)

	mOK := runIP6TablesOK(ctx, "-t", "mangle", "-C", "PREROUTING", "-i", "br0", "-d", "2000::/3", "-j", chainMangle)
	nOK := runIP6TablesOK(ctx, "-t", "nat", "-C", "POSTROUTING", "-o", wan.WAN2Iface, "-m", "mark", "--mark", wan.WAN2Mark+"/0xff", "-j", chainNat)
	fOK := true
	if e.cfg.StrictULA != "" {
		fOK = runIP6TablesOK(ctx, "-C", "FORWARD", "-i", "br0", "-s", e.cfg.StrictULA+"/128", "-d", "2000::/3", "-j", chainFilter)
	}

	if !(mOK && nOK && fOK && e.lastFP == desiredFP) {
		// Remove stale hooks if WAN2 iface/mark or ULA changed.
		if e.prevWan2Iface != "" && e.prevWan2Mark != "" && (e.prevWan2Iface != wan.WAN2Iface || e.prevWan2Mark != wan.WAN2Mark) {
			deleteRuleLoop(ctx, "-t", "nat", "-D", "POSTROUTING", "-o", e.prevWan2Iface, "-m", "mark", "--mark", e.prevWan2Mark+"/0xff", "-j", chainNat)
		}
		if e.prevStrictULA != "" && e.prevStrictULA != e.cfg.StrictULA {
			deleteRuleLoop(ctx, "-D", "FORWARD", "-i", "br0", "-s", e.prevStrictULA+"/128", "-d", "2000::/3", "-j", chainFilter)
		}

		if err := applyRules(ctx, wan, effW1, effW2, e.cfg.StrictULA); err != nil {
			return failSnap("下发 ip6tables 规则失败：" + err.Error())
		}
		e.lastFP = desiredFP
		e.prevWan2Iface = wan.WAN2Iface
		e.prevWan2Mark = wan.WAN2Mark
		e.prevStrictULA = e.cfg.StrictULA
		e.writeStateFileLocked(wan)
		fmt.Printf("dualwan-ipv6: 规则已同步 (WAN1=%s/%s, WAN2=%s/%s, WAN2设备=%d台, 主出口白名单=%d台, 清理原厂裸规则=%d条)\n",
			wan.WAN1Iface, wan.WAN1Mark, wan.WAN2Iface, wan.WAN2Mark, len(effW2), len(effW1), cleanedNow)
	}

	// Read live counters for UI display.
	snap.MacCounters, snap.TotalMangle = readMangleCounters(ctx)
	snap.NatDW6 = readChainTotalCounter(ctx, "nat", chainNat)
	snap.NatStock = readChainTotalCounter(ctx, "nat", "nat66_post")
	if e.cfg.StrictULA != "" {
		snap.FilterActive = true
		snap.FilterDrop = readChainTotalCounter(ctx, "filter", chainFilter)
	}
	snap.OK = true
	snap.ActiveRulesApplied = true
	e.snap = snap
	return cloneSnapshot(snap)
}

func (e *Engine) writeStateFileLocked(wan WANInfo) {
	if e.runtimeDir == "" {
		return
	}
	_ = os.MkdirAll(e.runtimeDir, 0o755)
	content := fmt.Sprintf("WAN1_IF=%s\nWAN1_MK=%s\nWAN2_IF=%s\nWAN2_MK=%s\nWAN2_TB=%s\nSTRICT_ULA=%s\n",
		wan.WAN1Iface, wan.WAN1Mark, wan.WAN2Iface, wan.WAN2Mark, wan.WAN2Table, e.cfg.StrictULA)
	_ = os.WriteFile(filepath.Join(e.runtimeDir, "dw6-state"), []byte(content), 0o600)
}

func (e *Engine) Diagnostics(ctx context.Context) string {
	if e.mockMode {
		return "=== 本地预览模式 (Mock) ===\nWAN1: ppp0 (0x2 / table.DEV.IP.IF2)\nWAN2: nbif1 (0x3 / table.DEV.IP.IF3)\nChain ZTEPLUS_PLUG_DW6_M: 2 active MAC rules\nChain ZTEPLUS_PLUG_DW6_N: MASQUERADE -o nbif1 mark 0x3/0xff\nChain V6LanBindWan: clean (0 bare rules)\n"
	}
	var buf strings.Builder
	sections := []struct {
		title string
		bin   string
		args  []string
	}{
		{"ip -4 rule show", "ip", []string{"-4", "rule", "show"}},
		{"ip -6 rule show", "ip", []string{"-6", "rule", "show"}},
		{"原厂 V6LanBindWan (mangle)", "ip6tables", []string{"-t", "mangle", "-nvL", "V6LanBindWan"}},
		{"分流链 " + chainMangle + " (mangle)", "ip6tables", []string{"-t", "mangle", "-nvL", chainMangle}},
		{"出站伪装 " + chainNat + " (nat)", "ip6tables", []string{"-t", "nat", "-nvL", chainNat}},
		{"原厂 nat66_post (nat)", "ip6tables", []string{"-t", "nat", "-nvL", "nat66_post"}},
		{"ULA 防回落 " + chainFilter + " (filter)", "ip6tables", []string{"-nvL", chainFilter}},
	}
	for _, sec := range sections {
		buf.WriteString("=== " + sec.title + " ===\n")
		out, err := runCmd(ctx, sec.bin, sec.args...)
		if err != nil {
			buf.WriteString("(未启用或不可用)\n")
		} else {
			buf.WriteString(strings.TrimSpace(out) + "\n")
		}
		buf.WriteString("\n")
	}
	for family, tool := range map[string]string{"4": "iptables", "6": "ip6tables"} {
		for tag, table := range map[string]string{"M": "mangle", "F": "filter"} {
			for _, slot := range []string{"A", "B"} {
				chain := "ZTEPLUS_PLUG_DW" + family + tag + slot
				if out, err := runCmd(ctx, tool, "-t", table, "-nvL", chain); err == nil {
					buf.WriteString(out + "\n")
				}
			}
		}
	}
	return buf.String()
}

func (e *Engine) Cleanup(ctx context.Context) {
	if e.mockMode {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.previous = nil
	e.pauseUntil = time.Time{}
	e.fps = nil
	for _, v := range []bool{false, true} {
		for _, g := range []bool{true, false} {
			_ = e.install(ctx, v, g, nil)
		}
	}
	deleteRuleLoop(ctx, "-t", "mangle", "-D", "PREROUTING", "-i", "br0", "-d", "2000::/3", "-j", chainMangle)
	_, _ = runCmd(ctx, "ip6tables", "-t", "mangle", "-F", chainMangle)
	_, _ = runCmd(ctx, "ip6tables", "-t", "mangle", "-X", chainMangle)

	if e.prevWan2Iface != "" && e.prevWan2Mark != "" {
		deleteRuleLoop(ctx, "-t", "nat", "-D", "POSTROUTING", "-o", e.prevWan2Iface, "-m", "mark", "--mark", e.prevWan2Mark+"/0xff", "-j", chainNat)
	}
	_, _ = runCmd(ctx, "ip6tables", "-t", "nat", "-F", chainNat)
	_, _ = runCmd(ctx, "ip6tables", "-t", "nat", "-X", chainNat)

	if e.prevStrictULA != "" {
		deleteRuleLoop(ctx, "-D", "FORWARD", "-i", "br0", "-s", e.prevStrictULA+"/128", "-d", "2000::/3", "-j", chainFilter)
	}
	_, _ = runCmd(ctx, "ip6tables", "-F", chainFilter)
	_, _ = runCmd(ctx, "ip6tables", "-X", chainFilter)
	e.lastFP = ""
}

func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), errors.New(msg)
	}
	return out.String(), nil
}

func runIP6TablesOK(ctx context.Context, args ...string) bool {
	_, err := runCmd(ctx, "ip6tables", args...)
	return err == nil
}

func deleteRuleLoop(ctx context.Context, args ...string) {
	for i := 0; i < 8; i++ {
		if _, err := runCmd(ctx, "ip6tables", args...); err != nil {
			break
		}
	}
}

func detectWANs(ctx context.Context, wantW2 string, stock StockRuntime) (WANInfo, error) {
	out, err := runCmd(ctx, "ip", "-6", "rule", "show")
	if err != nil {
		return WANInfo{}, fmt.Errorf("读取 ip -6 rule 失败: %w", err)
	}
	return stock.resolve(out, wantW2)
}

func parseIP6Rules(out, wantW2 string) (WANInfo, error) {
	t2if := map[string]string{}
	t2mk := map[string]string{}
	var order []string

	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "unreachable") || strings.Contains(line, "prohibit") {
			continue
		}
		fields := strings.Fields(line)
		for i := 0; i < len(fields); i++ {
			if fields[i] == "oif" && i+3 < len(fields) && fields[i+2] == "lookup" {
				iface := fields[i+1]
				tbl := fields[i+3]
				low := strings.ToLower(iface)
				if low == "lo" || low == "br0" || strings.HasPrefix(low, "br-") || strings.HasPrefix(low, "sidestore") {
					continue
				}
				if _, exists := t2if[tbl]; !exists {
					t2if[tbl] = iface
					order = append(order, tbl)
				}
			}
			if fields[i] == "fwmark" && i+3 < len(fields) && fields[i+2] == "lookup" {
				mk := fields[i+1]
				if cut, _, ok := strings.Cut(mk, "/"); ok {
					mk = cut
				}
				lowMk := strings.ToLower(mk)
				if lowMk == "0xfe" || lowMk == "254" || lowMk == "0" || lowMk == "0x0" {
					continue
				}
				tbl := fields[i+3]
				if _, exists := t2mk[tbl]; !exists {
					t2mk[tbl] = normalizeHexMark(lowMk)
				}
			}
		}
	}

	type entry struct {
		iface, mark, tbl string
	}
	var wans []entry
	for _, tbl := range order {
		if iface, ok1 := t2if[tbl]; ok1 {
			if mk, ok2 := t2mk[tbl]; ok2 && mk != "" {
				wans = append(wans, entry{iface: iface, mark: mk, tbl: tbl})
			}
		}
	}
	if len(wans) < 2 {
		return WANInfo{}, errors.New("未从 ip -6 rule 探测到双 WAN 策略路由（请确认原厂双 WAN 已开启）")
	}
	i1, i2 := 0, 1
	if wantW2 != "" {
		found := -1
		for idx, w := range wans {
			if w.iface == wantW2 {
				found = idx
				break
			}
		}
		if found < 0 {
			return WANInfo{}, fmt.Errorf("未在 ip -6 rule 中找到指定 WAN2 网卡：%s", wantW2)
		}
		i2 = found
		if i1 == i2 {
			if i2 == 0 {
				i1 = 1
			} else {
				i1 = 0
			}
		}
	}
	return WANInfo{
		WAN1Iface: wans[i1].iface,
		WAN1Mark:  wans[i1].mark,
		WAN1Table: wans[i1].tbl,
		WAN2Iface: wans[i2].iface,
		WAN2Mark:  wans[i2].mark,
		WAN2Table: wans[i2].tbl,
		Detected:  true,
	}, nil
}

func normalizeHexMark(raw string) string {
	v, err := strconv.ParseUint(raw, 0, 32)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("0x%x", v)
}

func detectWAN2GlobalIPv6(ctx context.Context, iface string) string {
	out, err := runCmd(ctx, "ip", "-6", "addr", "show", "dev", iface)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] == "inet6" && strings.Contains(line, "scope global") {
				addr := fields[i+1]
				if cut, _, ok := strings.Cut(addr, "/"); ok {
					addr = cut
				}
				if strings.HasPrefix(strings.ToLower(addr), "2") || strings.HasPrefix(strings.ToLower(addr), "3") {
					return addr
				}
			}
		}
	}
	return ""
}

func checkWAN2DefaultRoute(ctx context.Context, table, iface string) bool {
	out, err := runCmd(ctx, "ip", "-6", "route", "show", "table", table)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "default ") && strings.Contains(line, "dev "+iface+" ") {
			return true
		}
	}
	return false
}

func isBareV6BugRule(line, wan2Mark string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed == fmt.Sprintf("-A V6LanBindWan -j MARK --set-xmark %s/0xff", wan2Mark) ||
		trimmed == fmt.Sprintf("-A V6LanBindWan -j MARK --set-xmark %s/0x000000ff", wan2Mark)
}

func countStockV6BugRules(ctx context.Context, wan2Mark string) int {
	out, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-S", "V6LanBindWan")
	if err != nil {
		return 0
	}
	cnt := 0
	for _, line := range strings.Split(out, "\n") {
		if isBareV6BugRule(line, wan2Mark) {
			cnt++
		}
	}
	return cnt
}

func cleanStockV6Bug(ctx context.Context, wan2Mark string) int {
	cleaned := 0
	for i := 0; i < 32; i++ {
		if countStockV6BugRules(ctx, wan2Mark) == 0 {
			break
		}
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-D", "V6LanBindWan", "-j", "MARK", "--set-xmark", wan2Mark+"/0xff"); err != nil {
			break
		}
		cleaned++
	}
	return cleaned
}

func detectStockWan2Bindings(ctx context.Context, wan2Mark string) ([]string, map[string]string) {
	ipByMac := map[string]string{}
	out, err := runCmd(ctx, "iptables", "-t", "mangle", "-S", "V4PolicyRoute")
	if err != nil {
		return nil, ipByMac
	}
	boundIPs := map[string]bool{}
	mkShort := wan2Mark + "/0xff"
	mkFull := wan2Mark + "/0x000000ff"
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "MARK") || (!strings.Contains(line, mkShort) && !strings.Contains(line, mkFull)) {
			continue
		}
		fields := strings.Fields(line)
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] == "-s" {
				ip := strings.TrimSuffix(fields[i+1], "/32")
				boundIPs[ip] = true
			}
		}
	}
	if len(boundIPs) == 0 {
		return nil, ipByMac
	}
	arpRaw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil, ipByMac
	}
	var macs []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(arpRaw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		ip := fields[0]
		if !boundIPs[ip] {
			continue
		}
		if mac, ok := NormalizeMAC(fields[3]); ok && !seen[mac] {
			seen[mac] = true
			macs = append(macs, mac)
			ipByMac[mac] = ip
		}
	}
	slices.Sort(macs)
	return macs, ipByMac
}

func applyRules(ctx context.Context, wan WANInfo, effW1, effW2 []string, strictULA string) error {
	// Step 3: NAT66 MASQUERADE
	if _, err := runCmd(ctx, "ip6tables", "-t", "nat", "-N", chainNat); err != nil {
		if _, err := runCmd(ctx, "ip6tables", "-t", "nat", "-F", chainNat); err != nil {
			return err
		}
	}
	if _, err := runCmd(ctx, "ip6tables", "-t", "nat", "-A", chainNat, "-o", wan.WAN2Iface, "-m", "mark", "--mark", wan.WAN2Mark+"/0xff", "-j", "MASQUERADE"); err != nil {
		return err
	}
	if !runIP6TablesOK(ctx, "-t", "nat", "-C", "POSTROUTING", "-o", wan.WAN2Iface, "-m", "mark", "--mark", wan.WAN2Mark+"/0xff", "-j", chainNat) {
		if _, err := runCmd(ctx, "ip6tables", "-t", "nat", "-A", "POSTROUTING", "-o", wan.WAN2Iface, "-m", "mark", "--mark", wan.WAN2Mark+"/0xff", "-j", chainNat); err != nil {
			return err
		}
	}

	// Step 4: Mangle PREROUTING policy chain
	if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-N", chainMangle); err != nil {
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-F", chainMangle); err != nil {
			return err
		}
	}
	if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", chainMangle, "-m", "mark", "--mark", "0xfe/0xff", "-j", "RETURN"); err != nil {
		return err
	}
	for _, m := range effW1 {
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", chainMangle, "-m", "mac", "--mac-source", m, "-j", "MARK", "--set-xmark", wan.WAN1Mark+"/0xff"); err != nil {
			return err
		}
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", chainMangle, "-m", "mac", "--mac-source", m, "-j", "RETURN"); err != nil {
			return err
		}
	}
	for _, m := range effW2 {
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", chainMangle, "-m", "mac", "--mac-source", m, "-j", "MARK", "--set-xmark", wan.WAN2Mark+"/0xff"); err != nil {
			return err
		}
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", chainMangle, "-m", "mac", "--mac-source", m, "-j", "RETURN"); err != nil {
			return err
		}
	}
	if !runIP6TablesOK(ctx, "-t", "mangle", "-C", "PREROUTING", "-i", "br0", "-d", "2000::/3", "-j", chainMangle) {
		if _, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-A", "PREROUTING", "-i", "br0", "-d", "2000::/3", "-j", chainMangle); err != nil {
			return err
		}
	}

	// Step 5: Optional strict ULA anti-leak guard
	if strictULA != "" {
		if _, err := runCmd(ctx, "ip6tables", "-N", chainFilter); err != nil {
			if _, err := runCmd(ctx, "ip6tables", "-F", chainFilter); err != nil {
				return err
			}
		}
		if _, err := runCmd(ctx, "ip6tables", "-A", chainFilter, "-s", strictULA+"/128", "!", "-o", wan.WAN2Iface, "-j", "DROP"); err != nil {
			return err
		}
		if !runIP6TablesOK(ctx, "-C", "FORWARD", "-i", "br0", "-s", strictULA+"/128", "-d", "2000::/3", "-j", chainFilter) {
			if _, err := runCmd(ctx, "ip6tables", "-I", "FORWARD", "1", "-i", "br0", "-s", strictULA+"/128", "-d", "2000::/3", "-j", chainFilter); err != nil {
				return err
			}
		}
	} else if runIP6TablesOK(ctx, "-S", chainFilter) {
		_, _ = runCmd(ctx, "ip6tables", "-F", chainFilter)
		_, _ = runCmd(ctx, "ip6tables", "-X", chainFilter)
	}
	return nil
}

func readMangleCounters(ctx context.Context) (map[string]Counter, Counter) {
	out, err := runCmd(ctx, "ip6tables", "-t", "mangle", "-nvxL", chainMangle)
	if err != nil {
		out, err = runCmd(ctx, "ip6tables", "-t", "mangle", "-nvL", chainMangle)
		if err != nil {
			return map[string]Counter{}, Counter{}
		}
	}
	return parseMangleCounters(out)
}

func parseMangleCounters(out string) (map[string]Counter, Counter) {
	res := map[string]Counter{}
	var total Counter
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 || fields[2] != "MARK" {
			continue
		}
		pkts := parseCountUnit(fields[0])
		bytesVal := parseCountUnit(fields[1])
		for i := 8; i < len(fields)-1; i++ {
			if fields[i] == "MAC" {
				if mac, ok := NormalizeMAC(fields[i+1]); ok {
					c := Counter{Packets: pkts, Bytes: bytesVal}
					res[mac] = c
					total.Packets += pkts
					total.Bytes += bytesVal
				}
			}
		}
	}
	return res, total
}

func readChainTotalCounter(ctx context.Context, table, chain string) Counter {
	args := []string{"-nvxL", chain}
	if table != "" && table != "filter" {
		args = append([]string{"-t", table}, args...)
	}
	out, err := runCmd(ctx, "ip6tables", args...)
	if err != nil {
		args = []string{"-nvL", chain}
		if table != "" && table != "filter" {
			args = append([]string{"-t", table}, args...)
		}
		out, err = runCmd(ctx, "ip6tables", args...)
		if err != nil {
			return Counter{}
		}
	}
	var total Counter
	lines := strings.Split(out, "\n")
	for idx, line := range lines {
		if idx < 2 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		total.Packets += parseCountUnit(fields[0])
		total.Bytes += parseCountUnit(fields[1])
	}
	return total
}

func parseCountUnit(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := uint64(1)
	last := s[len(s)-1]
	switch last {
	case 'K', 'k':
		mult = 1000
		s = s[:len(s)-1]
	case 'M', 'm':
		mult = 1000 * 1000
		s = s[:len(s)-1]
	case 'G', 'g':
		mult = 1000 * 1000 * 1000
		s = s[:len(s)-1]
	}
	if v, err := strconv.ParseUint(s, 10, 64); err == nil {
		return v * mult
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f >= 0 {
		return uint64(f * float64(mult))
	}
	return 0
}
