package applet

import (
	"encoding/xml"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Display-only snapshot. Keep the configured stock bindings separate from the
// active IPv4/IPv6 decisions, including those made by the plugin.
type RuleView struct {
	BoundIPs   []string
	BoundPorts []int
	Ratio      string
	Defaults   [2]string
	PortRoutes [2]map[int]string
}

func stockRuleView(dual, balance, bridge string) RuleView {
	var v RuleView
	d, b := fields(dual), fields(balance)
	if d["Enable"] != "1" {
		return v
	}
	if b["Enable"] == "1" {
		a, e1 := strconv.Atoi(b["FirWanLoadRatio"])
		c, e2 := strconv.Atoi(b["SecWanLoadRatio"])
		if e1 == nil && e2 == nil && a > 0 && c > 0 {
			v.Ratio = strconv.Itoa(a) + " : " + strconv.Itoa(c)
		}
		return v
	}
	if d["BindEnable"] != "1" {
		return v
	}
	if d["Mode"] == "1" {
		for _, s := range strings.Split(canonicalList(d["BindIpAddress"]), ",") {
			if addr, err := netip.ParseAddr(s); err == nil && addr.Is4() && !addr.IsUnspecified() {
				v.BoundIPs = append(v.BoundIPs, s)
			}
		}
	} else if d["Mode"] == "0" {
		var t struct {
			Rows []struct {
				Items []struct {
					Key   string `xml:"name,attr"`
					Value string `xml:"val,attr"`
				} `xml:"DM"`
			} `xml:"Row"`
		}
		if xml.Unmarshal([]byte(bridge), &t) != nil {
			return v
		}
		names := strings.Split(canonicalList(d["LANViewName"]), ",")
		for _, row := range t.Rows {
			var alias, view string
			for _, item := range row.Items {
				if item.Key == "Alias" {
					alias = item.Value
				}
				if item.Key == "ViewName" {
					view = strings.ToLower(item.Value)
				}
			}
			if view == "" || !slices.Contains(names, view) || !strings.HasPrefix(alias, "LAN") {
				continue
			}
			n, err := strconv.Atoi(strings.TrimPrefix(alias, "LAN"))
			if err == nil && n >= 1 && n <= 4 && alias != "LAN"+d["WanIFID"] {
				v.BoundPorts = append(v.BoundPorts, n)
			}
		}
		slices.Sort(v.BoundPorts)
		v.BoundPorts = slices.Compact(v.BoundPorts)
	}
	return v
}
