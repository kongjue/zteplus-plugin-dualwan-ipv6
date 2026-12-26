package applet

import (
	"context"
	"encoding/xml"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Match one interface by the live policy table, never by its XML row number.
// Return only a tri-state flag. Other values, including DNS, stay local.
func ipv6Switch(raw, table string) string {
	name, ok := strings.CutPrefix(table, "table.")
	if !ok || !strings.HasPrefix(name, "DEV.IP.IF") {
		return "unknown"
	}
	var db struct {
		Rows []struct {
			Items []struct {
				Key   string `xml:"name,attr"`
				Value string `xml:"val,attr"`
			} `xml:"DM"`
		} `xml:"Row"`
	}
	if xml.Unmarshal([]byte(raw), &db) != nil {
		return "unknown"
	}
	found := false
	result := "unknown"
	for _, row := range db.Rows {
		var id, flag string
		for _, item := range row.Items {
			switch item.Key {
			case "ViewName":
				id = item.Value
			case "IPv6Enable":
				flag = item.Value
			}
		}
		if id != name {
			continue
		}
		if found {
			return "unknown"
		}
		found = true
		if flag == "1" {
			result = "on"
		} else if flag == "0" {
			result = "off"
		}
	}
	return result
}

// A maintenance pause is volatile and cannot replace the stock physical switch.
// Keep route marks intact. Only suppress public forwarding to WAN2.
func (e *Engine) pause(ctx context.Context, on bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !on {
		if e.pauseUntil.IsZero() {
			return nil
		}
		return e.resumeLocked()
	}
	if !e.pauseUntil.IsZero() || e.previous != nil {
		return fmt.Errorf("已有暂停或试用任务")
	}
	s := e.snap
	if !s.OK || s.Manager.Recovery != "dual" {
		return fmt.Errorf("请先确认 WAN2 双栈正常")
	}
	until := time.Now().Add(10 * time.Minute)
	e.pauseUntil = until
	s = e.reconcile(ctx)
	if !s.OK || s.Manager.Recovery != "dual" || ctx.Err() != nil {
		if err := e.resumeLocked(); err != nil {
			return err
		}
		return fmt.Errorf("暂停未完成，已撤回。%s", s.Error)
	}
	time.AfterFunc(time.Until(until), func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.pauseUntil == until {
			_ = e.resumeLocked()
		}
	})
	return nil
}

func (e *Engine) resumeLocked() error {
	e.pauseUntil = time.Time{}
	s := e.reconcile(context.Background())
	if s.Manager.Error != "" {
		return fmt.Errorf("已取消暂停，请检查规则同步：%s", s.Manager.Error)
	}
	return nil
}

// Retain only the last enabled configuration in process memory. Do not expose
// addresses in the status response. A changed binding must be reviewed before
// accepting a recovered line, even when both IP families are already up.
type uplinkBaseline struct {
	port                                 int
	mode, boundIPs, boundMACs, lan, ipv6 string
}
type switchMonitor struct {
	before        uplinkBaseline
	off, checking bool
}

func canonicalList(raw string) string {
	items := strings.FieldsFunc(strings.ToLower(raw), func(c rune) bool { return c == ',' || c == ' ' || c == ';' })
	slices.Sort(items)
	return strings.Join(slices.Compact(items), ",")
}
func (m *switchMonitor) observe(s *Status, raw string) {
	h := s.Hardware
	if !h.Known {
		return
	}
	if !h.Enabled {
		m.off = true
		return
	}
	f := fields(raw)
	now := uplinkBaseline{h.Port, h.Mode, canonicalList(f["BindIpAddress"]), canonicalList(f["BindMacAddress"]), canonicalList(f["LANViewName"]), s.IPv6Switch}
	if m.off {
		m.checking = m.before.port > 0
		m.off = false
	}
	if m.checking {
		b := m.before
		if b.port != now.port {
			s.Changes = append(s.Changes, "上联口")
		}
		if b.mode != now.mode {
			s.Changes = append(s.Changes, "分流模式")
		}
		if b.boundIPs != now.boundIPs || b.boundMACs != now.boundMACs {
			s.Changes = append(s.Changes, "设备绑定")
		}
		if b.lan != now.lan {
			s.Changes = append(s.Changes, "端口绑定")
		}
		if b.ipv6 != "unknown" && b.ipv6 != now.ipv6 {
			s.Changes = append(s.Changes, "IPv6 开关")
		}
		if len(s.Changes) > 0 || s.Recovery != "dual" {
			return
		}
		m.checking = false
	}
	if now.port > 0 && now.ipv6 != "unknown" {
		m.before = now
	}
}
