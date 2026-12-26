package applet

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testMAC = "02:00:00:00:02:49"

func TestPortGuardAndDualStack(t *testing.T) {
	c := DefaultConfig()
	c.Manager = Policy{Mode: "port", Ports: []int{2}, V4: map[string]string{testMAC: "wan2"}, Failover: true}
	c.Wan1Devices = []string{testMAC}
	if err := c.ValidateAndNormalize(); err != nil {
		t.Fatal(err)
	}
	var s SyncSnapshot
	for i := range s.Manager.Links {
		s.Manager.Links[i].Ready = true
	}
	v4, v6 := plan(c, s, false, nil), plan(c, s, true, nil)
	if v4.Routes[testMAC] != "wan2" || v6.Routes[testMAC] != "wan1" || v6.Ports[2] != "wan2" {
		t.Fatal(v4, v6)
	}
	w := WANInfo{WAN1Iface: "ppp0", WAN2Iface: "nbif1", WAN1Mark: "0x2", WAN2Mark: "0x3"}
	m := strings.Join(v6.rules(w, true, false), " ")
	if !strings.Contains(m, "0xfe/0xff") || !strings.Contains(m, testMAC+" -j MARK --set-xmark 0x2/0xff") || strings.Index(m, testMAC) > strings.Index(m, "eth2") {
		t.Fatal(m)
	}
	g := strings.Join(v4.rules(w, false, true), " ")
	if !strings.Contains(g, "192.168.0.0/16 -j RETURN") || !strings.Contains(g, testMAC+" ! -o nbif1 -j DROP") {
		t.Fatal(g)
	}
	s.Manager.Links[1].Ready = false
	p := plan(c, s, false, nil)
	if p.Ports[2] != "wan1" || p.Routes[testMAC] != "block" || plan(c, s, true, nil).Ports[2] != "wan2" {
		t.Fatal(p)
	}
	s.Manager.Links[1].Ready = true
	if plan(c, s, false, nil).Ports[2] != "wan2" {
		t.Fatal("no recovery")
	}
}

func TestStockAndValidation(t *testing.T) {
	h := hardware(`<Tbl><Row><DM name="Enable" val="1"/><DM name="WanIFID" val="1"/><DM name="BindEnable" val="1"/><DM name="Mode" val="1"/></Row></Tbl>`, "")
	if h.Port != 1 || !h.Enabled || h.Mode != "设备绑定" {
		t.Fatal(h)
	}
	c := DefaultConfig()
	if len(plan(c, SyncSnapshot{}, true, nil).rules(WANInfo{}, true, false)) > 0 {
		t.Fatal("unexpected default overlay")
	}
	for _, p := range []Policy{{Mode: "port"}, {Mode: "port", Ports: []int{5}}, {Mode: "balance", Ratio: 111}, {Mode: "other"}, {V4: map[string]string{testMAC: "invalid"}}} {
		c.Manager = p
		if c.ValidateAndNormalize() == nil {
			t.Fatal(p)
		}
	}
	c.Manager = Policy{Deny6: []string{testMAC}}
	c.Wan1Devices = []string{testMAC}
	if c.ValidateAndNormalize() == nil {
		t.Fatal("accepted conflict")
	}
}
func TestProbeAndBalance(t *testing.T) {
	q := Quality{Ready: true}
	for i := 1; i <= 3; i++ {
		q = q.sample(true, true, false, 0)
		if q.Ready != (i < 3) {
			t.Fatal(q)
		}
	}
	for i := 1; i <= 2; i++ {
		q = q.sample(true, true, true, 12)
		if q.Ready != (i == 2) {
			t.Fatal(q)
		}
	}
	if q.Lost != 3 || q.Samples != 5 || q.RTT != 12 {
		t.Fatal(q)
	}
	c := DefaultConfig()
	c.Manager.Mode = "balance"
	c.Manager.Ratio = 99
	var s SyncSnapshot
	for i := range s.Manager.Links {
		s.Manager.Links[i] = q
	}
	ds := []HostDevice{{MAC: testMAC, Interface: "br0", Online: true}, {MAC: "02:00:00:00:00:10", Interface: "nbif1", Online: true}}
	for _, v6 := range []bool{true, false} {
		p := plan(c, s, v6, ds)
		if len(p.Routes) != 1 || p.Routes[testMAC] != "wan2" {
			t.Fatal(p)
		}
	}
}

func TestTrial(t *testing.T) {
	d := t.TempDir()
	e, err := NewEngine(d, t.TempDir(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.Manager.Mode = "port"
	c.Manager.Ports = []int{1}
	ctx := context.Background()
	if _, err = e.UpdateConfig(ctx, c); err == nil || e.Config().Manager.Mode != "stock" {
		t.Fatal("uplink conflict")
	}
	c.Manager.Ports = []int{2}
	if _, err = e.UpdateConfig(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(d, "config.json")); !os.IsNotExist(err) {
		t.Fatal("saved before confirm")
	}
	e.mu.Lock()
	e.deadline = time.Now().Add(-time.Second)
	err = e.finishLocked(true)
	e.mu.Unlock()
	if err == nil || e.Config().Manager.Mode != "stock" {
		t.Fatal("expired")
	}
	srv := NewServer(e, NewHostBridge())
	post := func(path string, in any) int {
		b, _ := json.Marshal(in)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest("POST", "/api/"+path, bytes.NewReader(b)))
		return w.Code
	}
	if post("config", c) != 200 || post("config", c) == 200 {
		t.Fatal("trial")
	}
	id := e.Snapshot().Manager.Pending
	if post("trial", map[string]any{"Pending": id - 1, "Keep": true}) != 409 || post("trial", map[string]any{"Pending": id, "Keep": true}) != 200 {
		t.Fatal("confirm")
	}
	saved, err := LoadConfig(d, "")
	if err != nil || saved.Manager.Mode != "port" {
		t.Fatal(saved, err)
	}
	if post("config", DefaultConfig()) != 200 || post("trial", map[string]any{"Pending": e.Snapshot().Manager.Pending}) != 200 || e.Config().Manager.Mode != "port" {
		t.Fatal("rollback")
	}
}

func TestStagedRulesPreserveLastHook(t *testing.T) {
	d := t.TempDir()
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	t.Setenv("HOOKS", filepath.Join(d, "hooks"))
	script := `#!/bin/sh
set -eu
shift 2
case "$1" in
 -C) shift; grep -Fqx -- "$*" "$HOOKS" ;;
 -S) test -f "$HOOKS.$2" ;;
 -N) touch "$HOOKS.$2" ;;
 -A) shift; if [ "$1" = PREROUTING ]; then echo "$*" >>"$HOOKS"; else test "$2" != fail; fi ;;
 -D) shift; grep -Fvx -- "$*" "$HOOKS" >"$HOOKS.tmp" || true; mv "$HOOKS.tmp" "$HOOKS" ;;
 -F) : ;;
 -X) rm "$HOOKS.$2" ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(d, "iptables"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	e := Engine{}
	install := func(r ...string) error { return e.install(context.Background(), false, false, r) }
	hooks := func() string { b, _ := os.ReadFile(os.Getenv("HOOKS")); return string(b) }
	if err := install("-j RETURN"); err != nil {
		t.Fatal(err)
	}
	old := hooks()
	if old == "" || install("fail") == nil || hooks() != old {
		t.Fatal("staging failure changed live hook")
	}
	if err := install("-j DROP"); err != nil || hooks() == old || strings.Count(hooks(), "PREROUTING") != 1 {
		t.Fatal(err, hooks())
	}
	if err := install(); err != nil || hooks() != "" {
		t.Fatal(err, hooks())
	}
}

func TestWAN2MasterRecovery(t *testing.T) {
	s := Status{Hardware: hardware(`<Tbl><Row><DM name="Enable" val="0"/><DM name="WebEnable" val="1"/><DM name="WanIFID" val="1"/></Row></Tbl>`, "")}
	s.Links[1].Ready = true
	s.Links[3].Ready = true
	s.checkRecovery()
	if s.Recovery != "off" || s.Links[1].Ready || s.Links[3].Ready {
		t.Fatal(s)
	}
	s.Hardware.Enabled = true
	s.checkRecovery()
	if s.Recovery != "waiting" {
		t.Fatal(s)
	}
	s.Links[1].Ready = true
	s.checkRecovery()
	if s.Recovery != "v4only" {
		t.Fatal(s)
	}
	s.Links[3].Ready = true
	s.checkRecovery()
	if s.Recovery != "dual" {
		t.Fatal(s)
	}
}

func TestReadIndependentSwitch(t *testing.T) {
	row := `<Row><DM name="ViewName" val="DEV.IP.IF3"/><DM name="IPv6Enable" val="0"/></Row>`
	raw := `<Tbl><Row><DM name="ViewName" val="DEV.IP.IF2"/><DM name="IPv6Enable" val="1"/></Row>` + row + "</Tbl>"
	if ipv6Switch(raw, "table.DEV.IP.IF3") != "off" || ipv6Switch(raw, "table.DEV.IP.IF2") != "on" || ipv6Switch(raw, "table.DEV.IP.IF4") != "unknown" || ipv6Switch("<Tbl>"+row+row+"</Tbl>", "table.DEV.IP.IF3") != "unknown" {
		t.Fatal("wrong interface")
	}
	s := Status{Hardware: Hardware{Known: true, Enabled: true}, IPv6Switch: "off"}
	s.Links[3].Ready = true
	s.checkRecovery()
	if s.Recovery != "v6disabled" || s.Links[3].Ready {
		t.Fatal(s)
	}
}
func TestPause(t *testing.T) {
	p := Plan{Pause: true}
	w := WANInfo{WAN2Iface: "nbif1"}
	for _, v := range []bool{true, false} {
		r := strings.Join(p.rules(w, v, true), " ")
		if !strings.Contains(r, "-o nbif1 -j DROP") || len(p.rules(w, v, false)) != 0 {
			t.Fatal(r)
		}
		if !v && strings.Index(r, "192.168.0.0/16") > strings.Index(r, "-o nbif1") {
			t.Fatal(r)
		}
	}
	d := t.TempDir()
	e, _ := NewEngine(d, t.TempDir(), "", true)
	ctx := context.Background()
	e.Sync(ctx)
	if err := e.pause(ctx, true); err != nil || e.Snapshot().Manager.PauseUntil == 0 {
		t.Fatal(err)
	}
	if _, err := e.UpdateConfig(ctx, DefaultConfig()); err == nil {
		t.Fatal("overlapping change")
	}
	if err := e.pause(ctx, false); err != nil || e.Snapshot().Manager.PauseUntil != 0 {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "config.json")); !os.IsNotExist(err) {
		t.Fatal("persistent change")
	}
}

func TestMasterBindingReview(t *testing.T) {
	var m switchMonitor
	observe := func(enabled bool, ips, ip6 string) Status {
		s := Status{Hardware: Hardware{true, enabled, 1, "设备绑定"}, IPv6Switch: ip6, Recovery: "dual"}
		m.observe(&s, `<Tbl><Row><DM name="BindIpAddress" val="`+ips+`"/></Row></Tbl>`)
		return s
	}
	observe(true, "a,b", "on")
	observe(false, "", "unknown")
	s := observe(true, "b,a", "off")
	if len(s.Changes) != 1 || s.Changes[0] != "IPv6 开关" {
		t.Fatal(s)
	}
	s = observe(true, "b", "on")
	if len(s.Changes) != 1 || s.Changes[0] != "设备绑定" {
		t.Fatal(s)
	}
	s = observe(true, "b,a", "on")
	if len(s.Changes) != 0 || m.checking {
		t.Fatal(s)
	}
}
