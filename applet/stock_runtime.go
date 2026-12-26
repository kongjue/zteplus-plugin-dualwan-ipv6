package applet

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// SR1010 emits "SecWanLink]" (including the unmatched bracket).
var stockRole = regexp.MustCompile(`(?m)^[ \t]*(MainWanLink|SecWanLink)\]?[ \t]*:[ \t]*\[([01])\][ \t]*\[(DEV\.IP\.IF[0-9]+)\][ \t\r]*$`)

type StockRuntime struct {
	Main, Second           string
	MainUp, SecondUp       bool
	MainIface, SecondIface string
}

func parseRuntime(status, interfaces string) StockRuntime {
	var r StockRuntime
	for _, row := range stockRole.FindAllStringSubmatch(status, -1) {
		if row[1] == "MainWanLink" {
			if r.Main != "" {
				return StockRuntime{}
			}
			r.Main, r.MainUp = row[3], row[2] == "1"
		} else {
			if r.Second != "" {
				return StockRuntime{}
			}
			r.Second, r.SecondUp = row[3], row[2] == "1"
		}
	}
	if r.Main == "" || r.Second == "" || r.Main == r.Second {
		return StockRuntime{}
	}
	var id string
	for _, line := range strings.Split(interfaces, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "IF_ID":
			id = v
		case "IFName":
			if ifaceRE.MatchString(v) && v != "lo" && v != "br0" {
				switch id {
				case r.Main:
					r.MainIface = v
				case r.Second:
					r.SecondIface = v
				}
			}
			id = ""
		}
	}
	return r
}

func readRuntime(ctx context.Context) StockRuntime {
	out, err := runCmd(ctx, "sendcmd", "1", "dualwan_mgr", "show")
	if err != nil || !stockRole.MatchString(out) {
		return StockRuntime{}
	}
	names, _ := runCmd(ctx, "sendcmd", "1", "ipif_mgr", "show", "ipif")
	return parseRuntime(out, names)
}

// Exclude other policy tables before selecting roles. A running manager's
// positive identification must agree with both the kernel and any override.
func (r StockRuntime) resolve(raw, override string) (WANInfo, error) {
	if r.Main == "" {
		return parseIP6Rules(raw, override)
	}
	var rows [2][]string
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if f[i] != "lookup" {
				continue
			}
			switch f[i+1] {
			case "table." + r.Main:
				rows[0] = append(rows[0], line)
			case "table." + r.Second:
				rows[1] = append(rows[1], line)
			}
			break
		}
	}
	w, err := parseIP6Rules(strings.Join(append(rows[0], rows[1]...), "\n"), "")
	if err != nil {
		return WANInfo{}, fmt.Errorf("原厂主副线路对应的路由表尚未就绪")
	}
	if w.WAN1Iface == w.WAN2Iface || w.WAN1Mark == w.WAN2Mark ||
		(override != "" && override != w.WAN2Iface) || (r.MainIface != "" && r.MainIface != w.WAN1Iface) || (r.SecondIface != "" && r.SecondIface != w.WAN2Iface) {
		return WANInfo{}, errRuntimeConflict
	}
	return w, nil
}

var errRuntimeConflict = errors.New("原厂接口、指定网卡或路由标记不一致，暂停本轮分流更新")
