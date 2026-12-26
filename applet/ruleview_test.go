package applet

import "testing"

func TestStockRuleView(t *testing.T) {
	base := `<Tbl><Row><DM name="Enable" val="1"/><DM name="WanIFID" val="1"/><DM name="BindEnable" val="1"/>`
	dev := base + `<DM name="Mode" val="1"/><DM name="BindIpAddress" val="192.0.2.4,192.0.2.3,0.0.0.0,invalid,192.0.2.4"/></Row></Tbl>`
	if v := stockRuleView(dev, "", ""); len(v.BoundIPs) != 2 || v.BoundIPs[0] != "192.0.2.3" {
		t.Fatal(v)
	}
	ports := base + `<DM name="Mode" val="0"/><DM name="LANViewName" val="x,y"/></Row></Tbl>`
	bridge := `<Tbl><Row><DM name="Alias" val="LAN1"/><DM name="ViewName" val="x"/></Row><Row><DM name="ViewName" val="y"/><DM name="Alias" val="LAN3"/></Row></Tbl>`
	if v := stockRuleView(ports, "", bridge); len(v.BoundPorts) != 1 || v.BoundPorts[0] != 3 {
		t.Fatal(v)
	}
	if v := stockRuleView(dev, base+`<DM name="FirWanLoadRatio" val="3"/><DM name="SecWanLoadRatio" val="2"/></Row></Tbl>`, ""); v.Ratio != "3 : 2" || len(v.BoundIPs) != 0 {
		t.Fatal(v)
	}
}

func TestStockModeLabel(t *testing.T) {
	for _, tc := range []struct{ mode, lb, expected string }{
		{"1", "0", "设备绑定"}, {"0", "0", "端口绑定"}, {"1", "1", "负载均衡"}, {"0", "1", "负载均衡"},
	} {
		dual := `<Tbl><Row><DM name="Enable" val="1"/><DM name="BindEnable" val="1"/><DM name="Mode" val="` + tc.mode + `"/></Row></Tbl>`
		lb := `<Tbl><Row><DM name="Enable" val="` + tc.lb + `"/></Row></Tbl>`
		if h := hardware(dual, lb); !h.Known || !h.Enabled || h.Mode != tc.expected {
			t.Fatal(tc, h)
		}
	}
}
