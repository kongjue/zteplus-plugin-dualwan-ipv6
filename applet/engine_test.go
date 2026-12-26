package applet

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigMutualExclusion(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Wan1Devices = []string{"02:00:00:00:00:16"}
	cfg.Wan2Devices = []string{"02:00:00:00:00:16"}
	if err := cfg.ValidateAndNormalize(); err == nil {
		t.Fatal("expected mutual exclusion error when same MAC is in both WAN1 and WAN2")
	}

	cfg.Wan2Devices = nil
	cfg.ExtraWan2Macs = []string{"02-00-00-00-00-16"}
	if err := cfg.ValidateAndNormalize(); err == nil {
		t.Fatal("expected mutual exclusion error when same MAC is in both WAN1 and ExtraWan2Macs")
	}

	cfg.ExtraWan2Macs = []string{"02:00:00:00:02:49"}
	if err := cfg.ValidateAndNormalize(); err != nil {
		t.Fatalf("unexpected error for disjoint MACs: %v", err)
	}
}

func TestLegacyConfigMigration(t *testing.T) {
	dataDir := t.TempDir()
	legacyDir := t.TempDir()
	legacy := strings.Join([]string{
		"FOLLOW_STOCK_BIND=true",
		"CLEAN_V6_BUG=true",
		"WAN2_IFACE_OVERRIDE=nbif1",
		"STRICT_ULA=fde6:0001:0002::249",
		`WAN1_DEVICES=["02:00:00:00:00:16"]`,
		`WAN2_DEVICES=["02:00:00:00:00:16","02:00:00:00:02:49"]`,
		"EXTRA_WAN2_MACS=02:00:00:00:02:47",
	}, "\n")
	if err := os.WriteFile(filepath.Join(legacyDir, "config.txt"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dataDir, legacyDir)
	if err != nil {
		t.Fatalf("LoadConfig migration failed: %v", err)
	}
	if cfg.Wan2IfaceOverride != "nbif1" || cfg.StrictULA != "fde6:0001:0002::249" {
		t.Fatalf("unexpected migrated fields: %+v", cfg)
	}
	if len(cfg.Wan1Devices) != 1 || cfg.Wan1Devices[0] != "02:00:00:00:00:16" {
		t.Fatalf("expected wan1 preserved, got %v", cfg.Wan1Devices)
	}
	if len(cfg.Wan2Devices) != 1 || cfg.Wan2Devices[0] != "02:00:00:00:02:49" {
		t.Fatalf("expected conflict healed in favor of wan1, got %v", cfg.Wan2Devices)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config.json")); err != nil {
		t.Fatalf("expected migrated config.json to exist: %v", err)
	}
}

func TestParseIP6Rules(t *testing.T) {
	sample := `
0:	from all lookup local
2:	from all fwmark 0xfe/0xff prohibit
10010:	from all oif br0 lookup table.DEV.IP.IF1
10012:	from all fwmark 0x1/0xff lookup table.DEV.IP.IF1
10020:	from all oif ppp0 lookup table.DEV.IP.IF2
10022:	from all fwmark 0x2/0xff lookup table.DEV.IP.IF2
10030:	from all oif nbif1 lookup table.DEV.IP.IF3
10032:	from all fwmark 0x3/0xff lookup table.DEV.IP.IF3
`
	wan, err := parseIP6Rules(sample, "")
	if err != nil {
		t.Fatalf("parseIP6Rules failed: %v", err)
	}
	if wan.WAN1Iface != "ppp0" || wan.WAN1Mark != "0x2" || wan.WAN2Iface != "nbif1" || wan.WAN2Mark != "0x3" {
		t.Fatalf("unexpected WAN detection: %+v", wan)
	}
}

func TestIsBareV6BugRule(t *testing.T) {
	if !isBareV6BugRule("-A V6LanBindWan -j MARK --set-xmark 0x3/0xff", "0x3") {
		t.Fatal("expected bare rule to match")
	}
	if !isBareV6BugRule("-A V6LanBindWan -j MARK --set-xmark 0x3/0x000000ff", "0x3") {
		t.Fatal("expected bare full-mask rule to match")
	}
	if isBareV6BugRule("-A V6LanBindWan -m mac --mac-source 02:00:00:00:02:49 -j MARK --set-xmark 0x3/0xff", "0x3") {
		t.Fatal("must NOT match conditional MAC rule")
	}
	if isBareV6BugRule("-A V6LanBindWan -s fde6::249/128 -j MARK --set-xmark 0x3/0xff", "0x3") {
		t.Fatal("must NOT match conditional source rule")
	}
}

func TestParseMangleCounters(t *testing.T) {
	sample := `Chain ZTEPLUS_PLUG_DW6_M (1 references)
 pkts bytes target     prot opt in     out     source               destination
    0     0 RETURN     all      *      *       ::/0                 ::/0                 mark match 0xfe/0xff
 1902  600K MARK       all      *      *       ::/0                 ::/0                 MAC 02:00:00:00:02:49 MARK xset 0x3/0xff
 1902  600K RETURN     all      *      *       ::/0                 ::/0                 MAC 02:00:00:00:02:49
`
	m, total := parseMangleCounters(sample)
	c := m["02:00:00:00:02:49"]
	if c.Packets != 1902 || c.Bytes != 600000 || total.Packets != 1902 {
		t.Fatalf("unexpected counters: %+v total=%+v", c, total)
	}
}

func TestServerEndpointsAndMutualExclusion(t *testing.T) {
	eng, err := NewEngine(t.TempDir(), t.TempDir(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(eng, NewHostBridge())

	// GET /api/health
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("health status=%d", rr.Code)
	}

	// GET /api/state
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("state status=%d body=%s", rr.Code, rr.Body.String())
	}
	var st StateResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if !st.Sync.OK || len(st.Devices) == 0 {
		t.Fatalf("expected mock devices and ok state: %+v", st)
	}

	// PUT /api/config with conflict must fail 400
	badBody := `{"follow_stock_bind":true,"clean_v6_bug":true,"wan1_devices":["02:00:00:00:00:16"],"wan2_devices":["02:00:00:00:00:16"]}`
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(badBody)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on conflicting config, got %d: %s", rr.Code, rr.Body.String())
	}

	// PUT /api/config valid override of stock-bound device to WAN1
	goodBody := `{"follow_stock_bind":true,"clean_v6_bug":true,"wan1_devices":["02:00:00:00:02:49"],"wan2_devices":["02:00:00:00:01:68"]}`
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(goodBody)))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid config, got %d: %s", rr.Code, rr.Body.String())
	}
	var st2 StateResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &st2); err != nil {
		t.Fatal(err)
	}
	if len(st2.Sync.OverriddenMacs) != 1 || st2.Sync.OverriddenMacs[0] != "02:00:00:00:02:49" {
		t.Fatalf("expected stock-bound MAC overridden by WAN1, got %+v", st2.Sync.OverriddenMacs)
	}

	// Static UI index.html must be served cleanly without inline scripts
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "theme.css") || strings.Contains(rr.Body.String(), "<script>") {
		t.Fatalf("unexpected index.html response code=%d", rr.Code)
	}
}
