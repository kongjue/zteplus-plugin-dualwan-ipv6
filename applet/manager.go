package applet

import (
	"context"
	"encoding/xml"
	"fmt"
	"hash/fnv"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Policy struct {
	Mode     string            `json:"mode"`
	Ports    []int             `json:"ports"`
	Ratio    int               `json:"ratio"`
	V4       map[string]string `json:"v4"`
	Deny6    []string          `json:"deny6"`
	Failover bool              `json:"failover"`
	Probe    bool              `json:"probe"`
}

func (p *Policy) normalize(c *Config) error {
	if p.Mode == "" {
		p.Mode = "stock"
	}
	if !slices.Contains([]string{"stock", "device", "port", "balance"}, p.Mode) {
		return fmt.Errorf("未知分流模式")
	}
	if p.Ratio == 0 && p.Mode != "balance" {
		p.Ratio = 50
	}
	if p.Ratio < 1 || p.Ratio > 99 {
		return fmt.Errorf("WAN2 权重应为 1–99")
	}
	slices.Sort(p.Ports)
	p.Ports = slices.Compact(p.Ports)
	if p.Mode == "stock" {
		p.Failover = false
	}
	if p.Mode == "port" && len(p.Ports) == 0 {
		return fmt.Errorf("请选择接入设备的 LAN 口")
	}
	for _, n := range p.Ports {
		if n < 1 || n > 4 {
			return fmt.Errorf("无效 LAN 口")
		}
	}
	v := map[string]string{}
	for k, x := range p.V4 {
		m, ok := NormalizeMAC(k)
		if !ok || v[m] != "" || !slices.Contains([]string{"wan1", "wan2", "block"}, x) {
			return fmt.Errorf("IPv4 策略无效或重复")
		}
		v[m] = x
	}
	p.V4 = v
	var err error
	p.Deny6, err = normalizeMACSlice(p.Deny6)
	if err != nil {
		return err
	}
	for _, m := range p.Deny6 {
		if slices.Contains(c.Wan1Devices, m) || slices.Contains(c.Wan2Devices, m) || slices.Contains(c.ExtraWan2Macs, m) {
			return fmt.Errorf("IPv6 阻断和固定出口冲突")
		}
	}
	return nil
}

type Hardware struct {
	Known   bool
	Enabled bool
	Port    int
	Mode    string
}

func fields(raw string) map[string]string {
	var t struct {
		Items []struct {
			Name  string `xml:"name,attr"`
			Value string `xml:"val,attr"`
		} `xml:"Row>DM"`
	}
	r := map[string]string{}
	if xml.Unmarshal([]byte(raw), &t) == nil {
		for _, item := range t.Items {
			r[item.Name] = item.Value
		}
	}
	return r
}
func hardware(a, b string) Hardware {
	f := fields(a)
	n, _ := strconv.Atoi(f["WanIFID"])
	h := Hardware{Known: f["Enable"] == "0" || f["Enable"] == "1", Enabled: f["Enable"] == "1", Port: n, Mode: "未绑定"}
	if fields(b)["Enable"] == "1" {
		h.Mode = "负载均衡"
	} else if f["BindEnable"] == "1" {
		h.Mode = map[string]string{"0": "端口绑定", "1": "设备绑定"}[f["Mode"]]
	}
	return h
}

type Quality struct {
	Ready               bool
	Failures, Successes int
	RTT                 float64
	Samples, Lost       int
}
type Status struct {
	Rules      RuleView
	Runtime    StockRuntime
	Changes    []string
	IPv6Switch string
	PauseUntil int64
	Hardware   Hardware
	Recovery   string
	Links      [4]Quality
	Routes     [2]map[string]string
	Pending    int64
	Error      string
}

// The stock master switch may come back with only DHCPv4 enabled.
func (s *Status) checkRecovery() {
	h := s.Hardware
	switch {
	case !h.Known:
		s.Recovery = "unknown"
	case !h.Enabled:
		s.Recovery = "off"
		s.Links[1].Ready = false
		s.Links[3].Ready = false
	case s.IPv6Switch == "off":
		s.Recovery = "v6disabled"
		s.Links[3].Ready = false
	case s.Links[1].Ready && s.Links[3].Ready:
		s.Recovery = "dual"
	case s.Links[1].Ready:
		s.Recovery = "v4only"
	case s.Links[3].Ready:
		s.Recovery = "v6only"
	default:
		s.Recovery = "waiting"
	}
}

var latency = regexp.MustCompile(`time[=<]([0-9.]+)`)

func (q Quality) sample(route, probe, ok bool, rtt float64) Quality {
	q.RTT = 0
	if route && probe {
		q.Samples++
		if !ok {
			q.Lost++
		} else {
			q.RTT = rtt
		}
	}
	if !route || probe && !ok {
		q.Successes = 0
		q.Failures++
		if !route || q.Failures >= 3 {
			q.Ready = false
		}
	} else {
		q.Failures = 0
		q.Successes++
		if !probe || q.Successes >= 2 || q.Samples == 1 {
			q.Ready = true
		}
	}
	return q
}
func measure(ctx context.Context, i int, w WANInfo, probe, usable bool, q Quality) Quality {
	iface, table := w.WAN1Iface, w.WAN1Table
	if i%2 == 1 {
		iface, table = w.WAN2Iface, w.WAN2Table
	}
	family, cmd, addr := "-4", "ping", "223.5.5.5"
	if i >= 2 {
		family, cmd, addr = "-6", "ping6", "2400:3200::1"
	}
	ready := false
	if usable && iface != "" && table != "" {
		out, err := runCmd(ctx, "ip", family, "route", "show", "table", table)
		if err == nil {
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(l, "default ") && strings.Contains(l+" ", " dev "+iface+" ") {
					ready = true
				}
			}
		}
	}
	if !ready || !probe {
		return q.sample(ready, probe, false, 0)
	}
	sub, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()
	out, err := runCmd(sub, cmd, "-I", iface, "-c", "1", addr)
	var ms float64
	if m := latency.FindStringSubmatch(out); len(m) == 2 {
		ms, _ = strconv.ParseFloat(m[1], 64)
	}
	return q.sample(true, true, err == nil, ms)
}
func bucket(m string) int { h := fnv.New32a(); h.Write([]byte(m)); return int(h.Sum32() % 100) }

type Plan struct {
	Pause   bool
	Routes  map[string]string
	Ports   map[int]string
	Default string
}

func plan(c Config, s SyncSnapshot, v6 bool, devices []HostDevice) Plan {
	p := c.Manager
	q := s.Manager.Links[:2]
	if v6 {
		q = s.Manager.Links[2:]
	}
	resolve := func(x string, fixed bool) string {
		if x == "block" {
			return x
		}
		i := 0
		if x == "wan2" {
			i = 1
		}
		if q[i].Ready {
			return x
		}
		if !fixed && p.Failover && q[1-i].Ready {
			return []string{"wan2", "wan1"}[i]
		}
		return "block"
	}
	r := Plan{Routes: map[string]string{}, Ports: map[int]string{}}
	if p.Mode != "stock" {
		r.Default = resolve("wan1", false)
		if p.Mode == "port" {
			for _, n := range p.Ports {
				if n != s.Manager.Hardware.Port {
					r.Ports[n] = resolve("wan2", false)
				}
			}
		}
		if p.Mode == "balance" {
			for _, d := range devices {
				if m, ok := NormalizeMAC(d.MAC); ok && d.Online && d.Interface == "br0" && bucket(m) < p.Ratio {
					r.Routes[m] = resolve("wan2", false)
				}
			}
		}
	}
	if v6 {
		for _, m := range append(slices.Clone(c.Wan2Devices), c.ExtraWan2Macs...) {
			r.Routes[m] = resolve("wan2", true)
		}
		for _, m := range c.Wan1Devices {
			r.Routes[m] = resolve("wan1", true)
		}
		for _, m := range p.Deny6 {
			r.Routes[m] = "block"
		}
	} else {
		for m, x := range p.V4 {
			r.Routes[m] = resolve(x, true)
		}
	}
	return r
}

func (p Plan) rules(w WANInfo, v6, guard bool) []string {
	if p.Default == "" && len(p.Routes) == 0 && len(p.Ports) == 0 && !(guard && p.Pause && w.WAN2Iface != "") {
		return nil
	}
	var r []string
	if !v6 {
		for _, net := range strings.Fields("0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16 224.0.0.0/3") {
			r = append(r, "-d "+net+" -j RETURN")
		}
	}
	if guard && p.Pause && w.WAN2Iface != "" {
		r = append(r, "-o "+w.WAN2Iface+" -j DROP")
	}
	r = append(r, "-m mark --mark 0xfe/0xff -j RETURN")
	add := func(match, x string) {
		if x == "block" {
			if guard {
				r = append(r, match+"-j DROP")
			} else {
				r = append(r, match+"-j RETURN")
			}
			return
		}
		mark, iface := w.WAN1Mark, w.WAN1Iface
		if x == "wan2" {
			mark, iface = w.WAN2Mark, w.WAN2Iface
		}
		if guard {
			r = append(r, match+"! -o "+iface+" -j DROP")
		} else {
			r = append(r, match+"-j MARK --set-xmark "+mark+"/0xff")
		}
		r = append(r, match+"-j RETURN")
	}
	for _, m := range slices.Sorted(maps.Keys(p.Routes)) {
		add("-m mac --mac-source "+m+" ", p.Routes[m])
	}
	for _, n := range slices.Sorted(maps.Keys(p.Ports)) {
		add(fmt.Sprintf("-m physdev --physdev-in eth%d ", n), p.Ports[n])
	}
	if p.Default != "" {
		add("", p.Default)
	}
	return r
}

// Build a detached chain before switching hooks. Never flush an active chain.
func (e *Engine) install(ctx context.Context, v6, guard bool, rules []string) error {
	tool, family := "iptables", "4"
	if v6 {
		tool, family = "ip6tables", "6"
	}
	table, parent, tag := "mangle", "PREROUTING", "M"
	if guard {
		table, parent, tag = "filter", "FORWARD", "F"
	}
	prefix := "ZTEPLUS_PLUG_DW" + family + tag
	run := func(line string) error {
		_, err := runCmd(ctx, tool, strings.Fields("-t "+table+" "+line)...)
		return err
	}
	hook := " -i br0 "
	if v6 {
		hook += "-d 2000::/3 "
	}
	hook += "-j " + prefix
	active := func(k string) bool { return run("-C "+parent+hook+k) == nil }
	detach := func(k string) error {
		for active(k) {
			if err := run("-D " + parent + hook + k); err != nil {
				return err
			}
		}
		if run("-S "+prefix+k) == nil {
			if err := run("-F " + prefix + k); err != nil {
				return err
			}
			return run("-X " + prefix + k)
		}
		return nil
	}
	fp := strings.Join(rules, "|")
	if len(rules) == 0 && e.fps != nil && e.fps[prefix] == "off" {
		return nil
	}
	if e.fps == nil {
		e.fps = map[string]string{}
	}
	old, next := "A", "B"
	if !active(old) {
		old, next = next, old
	}
	if fp != "" && e.fps[prefix] == old+fp && active(old) {
		return nil
	}
	delete(e.fps, prefix)
	if err := detach(next); err != nil {
		return err
	}
	if len(rules) > 0 {
		if err := run("-N " + prefix + next); err != nil {
			return err
		}
		for _, r := range rules {
			if err := run("-A " + prefix + next + " " + r); err != nil {
				return fmt.Errorf("%s %s: %w", tool, tag, err)
			}
		}
		op := "-A " + parent
		if guard {
			op = "-I " + parent + " 1"
		}
		if err := run(op + hook + next); err != nil {
			return err
		}
	}
	if err := detach(old); err != nil {
		return err
	}
	if len(rules) > 0 {
		e.fps[prefix] = next + fp
	} else {
		e.fps[prefix] = "off"
	}
	return nil
}

// Recover an unambiguous primary PPPoE route on SR1010 after a single-WAN boot.
func primaryOnly(raw string) WANInfo {
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		for i, x := range f {
			if x == "oif" && i+3 < len(f) && f[i+1] == "ppp0" && f[i+2] == "lookup" {
				table := f[i+3]
				for _, l := range strings.Split(raw, "\n") {
					if strings.Contains(l, "unreachable") {
						continue
					}
					parts := strings.Fields(l)
					for j, y := range parts {
						if y == "fwmark" && j+3 < len(parts) && parts[j+2] == "lookup" && parts[j+3] == table && parts[j+1] == "0x2/0xff" {
							return WANInfo{WAN1Iface: "ppp0", WAN1Table: table, WAN1Mark: "0x2", Detected: true}
						}
					}
				}
			}
		}
	}
	return WANInfo{}
}
func (e *Engine) reconcile(ctx context.Context) SyncSnapshot {
	prev := e.snap.Manager
	var s SyncSnapshot
	var stockXML string
	var ws [2]WANInfo
	var ds []HostDevice
	if e.mockMode {
		s = e.syncMockLocked()
		s.Manager.IPv6Switch = "on"
		s.Manager.Hardware = Hardware{true, true, 1, "设备绑定"}
		for i := range s.Manager.Links {
			s.Manager.Links[i].Ready = true
		}
		for _, m := range s.StockWan2Macs {
			ds = append(ds, HostDevice{MAC: m, Interface: "br0", Online: true})
		}
	} else {
		stock := readRuntime(ctx)
		raw, _ := runCmd(ctx, "ip", "-4", "rule")
		var routeErr error
		ws[0], routeErr = stock.resolve(raw, e.cfg.Wan2IfaceOverride)
		wan6, err6 := detectWANs(ctx, e.cfg.Wan2IfaceOverride, stock)
		conflict := routeErr == errRuntimeConflict || err6 == errRuntimeConflict
		if !conflict {
			s = e.syncLinuxLocked(ctx, wan6, err6)
		} else {
			s.LastSyncAt = time.Now().Format(time.RFC3339)
		}
		s.Manager.Runtime = stock
		a, _ := runCmd(ctx, "sendcmd", "1", "DB", "p", "dualWan")
		b, _ := runCmd(ctx, "sendcmd", "1", "DB", "p", "loadbalance")
		stockXML = a
		s.Manager.Hardware = hardware(a, b)
		var bridge string
		if s.Manager.Hardware.Mode == "端口绑定" {
			bridge, _ = runCmd(ctx, "sendcmd", "1", "DB", "p", "Brport")
		}
		s.Manager.Rules = stockRuleView(a, b, bridge)
		if conflict {
			s.OK = false
			s.Error = errRuntimeConflict.Error()
			s.Manager.Error = s.Error
			if e.previous != nil {
				s.Manager.Pending = e.deadline.Unix()
			}
			if !e.pauseUntil.IsZero() {
				s.Manager.PauseUntil = e.pauseUntil.UnixMilli()
			}
			e.snap = s
			return cloneSnapshot(s)
		}
		ws[1] = s.WAN
		table := ws[0].WAN2Table
		if stock.Second != "" {
			table = "table." + stock.Second
		}
		if table == "" {
			table = ws[1].WAN2Table
		}
		s.Manager.IPv6Switch = "unknown"
		if table != "" {
			if rawIF, err := runCmd(ctx, "sendcmd", "1", "DB", "p", "IPInterface"); err == nil {
				s.Manager.IPv6Switch = ipv6Switch(rawIF, table)
			}
		}
		// If one family loses a rule, verify remaining marks before reusing its last mapping.
		var valid [4]bool
		for j, w := range ws {
			if w.Detected {
				e.lastWAN[j] = w
				valid[j*2] = true
				valid[j*2+1] = true
				continue
			}
			if j == 1 {
				raw, _ = runCmd(ctx, "ip", "-6", "rule")
			}
			w = e.lastWAN[j]
			if stock.Main != "" && (w.WAN1Table != "table."+stock.Main || w.WAN2Table != "table."+stock.Second) {
				w = WANInfo{}
			}
			if !w.Detected {
				w = ws[1-j]
			}
			if !w.Detected && stock.Main == "" {
				w = primaryOnly(raw)
			}
			ws[j] = w
			for k, t := range []string{w.WAN1Table, w.WAN2Table} {
				mk := []string{w.WAN1Mark, w.WAN2Mark}[k]
				if stock.Main != "" && ((k == 0 && stock.MainIface != "" && stock.MainIface != w.WAN1Iface) || (k == 1 && stock.SecondIface != "" && stock.SecondIface != w.WAN2Iface)) {
					continue
				}
				valid[2*j+k] = w.Detected && mk != "" && strings.Contains(raw, "fwmark "+mk+"/0xff lookup "+t) && strings.Contains(raw, "oif "+[]string{w.WAN1Iface, w.WAN2Iface}[k]+" lookup "+t)
			}
		}
		// WAN1 disappearing can make the v2 two-interface detector fail.
		// Permit WAN2 only if its previously installed NAT hook still exists.
		if valid[3] && !s.OK {
			w := ws[1]
			valid[3] = !s.WAN.Detected && w.WAN2Iface == e.prevWan2Iface && w.WAN2Mark == e.prevWan2Mark &&
				detectWAN2GlobalIPv6(ctx, w.WAN2Iface) != "" &&
				runIP6TablesOK(ctx, "-t", "nat", "-C", "POSTROUTING", "-o", w.WAN2Iface, "-m", "mark", "--mark", w.WAN2Mark+"/0xff", "-j", chainNat) &&
				runIP6TablesOK(ctx, "-t", "nat", "-C", chainNat, "-o", w.WAN2Iface, "-m", "mark", "--mark", w.WAN2Mark+"/0xff", "-j", "MASQUERADE")
		}
		done := make(chan int, 4)
		for i := range valid {
			go func(i int) {
				s.Manager.Links[i] = measure(ctx, i, ws[i/2], e.cfg.Manager.Probe, valid[i], prev.Links[i])
				done <- i
			}(i)
		}
		for range valid {
			<-done
		}
		ds = readARPDevices()
	}
	s.Manager.checkRecovery()
	if !e.mockMode {
		e.monitor.observe(&s.Manager, stockXML)
	}
	h := s.Manager.Hardware
	cfg := cloneConfig(e.cfg)
	if !e.mockMode && (cfg.Manager.Mode != "stock" || len(cfg.Manager.V4) > 0) && !ws[0].Detected {
		s.Manager.Error = "无法确认 IPv4 双 WAN 路由，检查原厂配置"
	}
	if cfg.Manager.Mode == "port" && (!h.Known || h.Port < 1 || h.Port > 4 || slices.Contains(cfg.Manager.Ports, h.Port)) {
		s.Manager.Error = "请核对 WAN2 上联口，不能同时选为设备入口"
		cfg.Manager.Ports = nil
	}
	for i, v6 := range []bool{false, true} {
		p := plan(cfg, s, v6, ds)
		if time.Now().Before(e.pauseUntil) {
			p.Pause = true
			s.Manager.PauseUntil = e.pauseUntil.UnixMilli()
			if !e.mockMode && (ws[i].WAN2Iface == "" || ws[i].WAN2Iface == ws[i].WAN1Iface || !ifaceRE.MatchString(ws[i].WAN2Iface)) {
				s.Manager.Error = "无法确认 WAN2 网卡，暂停保护不完整"
				continue
			}
		}
		s.Manager.Routes[i] = p.Routes
		if !e.mockMode && !ws[i].Detected {
			p.Default = ""
			p.Ports = nil
		}
		s.Manager.Rules.Defaults[i] = p.Default
		s.Manager.Rules.PortRoutes[i] = p.Ports
		if !e.mockMode {
			for _, guard := range []bool{true, false} {
				if err := e.install(ctx, v6, guard, p.rules(ws[i], v6, guard)); err != nil {
					s.Manager.Error = err.Error()
					break
				}
			}
		}
	}
	if s.Manager.Error != "" {
		s.OK = false
		s.Error = s.Manager.Error
	}
	if e.previous != nil {
		s.Manager.Pending = e.deadline.Unix()
	}
	e.snap = s
	return cloneSnapshot(s)
}
func (e *Engine) finishLocked(keep bool) error {
	if e.previous == nil {
		return fmt.Errorf("没有待确认的变更")
	}
	if keep && time.Now().Before(e.deadline) {
		if !e.snap.OK {
			return fmt.Errorf("同步异常，无法确认")
		}
		if err := SaveConfig(e.dataDir, e.cfg); err != nil {
			return err
		}
		e.previous = nil
		e.snap.Manager.Pending = 0
		return nil
	}
	e.cfg = *e.previous
	e.previous = nil
	e.lastFP = ""
	if s := e.reconcile(context.Background()); !s.OK {
		return fmt.Errorf("已恢复旧配置，规则需检查：%s", s.Error)
	}
	if keep {
		return fmt.Errorf("试用已过期")
	}
	return nil
}
