package applet

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

type HostDevice struct {
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Hostname  string `json:"hostname"`
	Alias     string `json:"alias"`
	Online    bool   `json:"online"`
	Interface string `json:"interface"`
	Vendor    string `json:"vendor"`
}

type HostBridge struct {
	baseURL string
	token   string
	client  *http.Client
}

func NewHostBridge() *HostBridge {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("RPKG_HOST_API")), "/")
	tok := strings.TrimSpace(os.Getenv("RPKG_HOST_TOKEN"))
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("RPKG_NOTIFY_TOKEN"))
	}
	return &HostBridge{
		baseURL: base,
		token:   tok,
		client: &http.Client{
			Timeout:   4 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		},
	}
}

func (h *HostBridge) Enabled() bool {
	return h != nil && h.baseURL != "" && h.token != ""
}

func (h *HostBridge) FetchDevices(ctx context.Context, mockMode bool) []HostDevice {
	if mockMode && !h.Enabled() {
		return []HostDevice{
			{MAC: "02:00:00:00:00:16", IP: "192.168.5.16", Hostname: "nas-home", Alias: "NAS 主机", Online: true, Interface: "eth2"},
			{MAC: "02:00:00:00:02:49", IP: "192.168.5.249", Hostname: "worker-a", Alias: "容器 A", Online: true, Interface: "eth2"},
			{MAC: "02:00:00:00:02:47", IP: "192.168.5.247", Hostname: "worker-b", Alias: "容器 B", Online: true, Interface: "eth2"},
			{MAC: "02:00:00:00:01:68", IP: "192.168.5.168", Hostname: "laptop", Alias: "工作电脑", Online: true, Interface: "wifi5g"},
		}
	}
	if h.Enabled() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/v1/devices", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+h.token)
			resp, err := h.client.Do(req)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var payload struct {
						OK      bool         `json:"ok"`
						Devices []HostDevice `json:"devices"`
					}
					if err := json.NewDecoder(resp.Body).Decode(&payload); err == nil {
						out := make([]HostDevice, 0, len(payload.Devices))
						for _, d := range payload.Devices {
							if mac, ok := NormalizeMAC(d.MAC); ok {
								d.MAC = mac
								out = append(out, d)
							}
						}
						return out
					}
				}
			}
		}
	}
	return readARPDevices()
}

func readARPDevices() []HostDevice {
	raw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []HostDevice
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] == "IP" {
			continue
		}
		mac, ok := NormalizeMAC(fields[3])
		if !ok || seen[mac] {
			continue
		}
		seen[mac] = true
		out = append(out, HostDevice{
			MAC:       mac,
			IP:        fields[0],
			Interface: fields[5],
			Online:    fields[2] != "0x0",
		})
	}
	return out
}

func (h *HostBridge) ReportSummary(ctx context.Context, snap SyncSnapshot) {
	if !h.Enabled() {
		return
	}
	var text string
	metrics := map[string]string{}
	if !snap.OK {
		text = "等待同步：" + snap.Error
		metrics["状态"] = "告警"
	} else {
		text = fmt.Sprintf("WAN2 %s 分流中 · %d 台设备 · 原厂Bug清理 %d 条",
			snap.WAN.WAN2Iface, len(snap.EffectiveWan2Macs), snap.TotalBugCleaned)
		metrics["WAN1"] = snap.WAN.WAN1Iface + " (" + snap.WAN.WAN1Mark + ")"
		metrics["WAN2"] = snap.WAN.WAN2Iface + " (" + snap.WAN.WAN2Mark + ")"
		metrics["WAN2设备"] = fmt.Sprintf("%d 台", len(snap.EffectiveWan2Macs))
		metrics["主出口白名单"] = fmt.Sprintf("%d 台", len(snap.EffectiveWan1Macs))
		metrics["分流包数"] = fmt.Sprintf("%d", snap.TotalMangle.Packets)
		metrics["原厂Bug"] = fmt.Sprintf("已清理 %d 条", snap.TotalBugCleaned)
	}
	body, err := json.Marshal(map[string]any{
		"text":    text,
		"metrics": metrics,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/v1/summary", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// SubscribeWANEvents watches host SSE events and triggers onWANChange on wan_changed.
func (h *HostBridge) SubscribeWANEvents(ctx context.Context, onWANChange func()) {
	if !h.Enabled() {
		return
	}
	sseClient := &http.Client{
		Transport: &http.Transport{Proxy: nil},
	}
	for {
		if ctx.Err() != nil {
			return
		}
		h.consumeEventsOnce(ctx, sseClient, onWANChange)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (h *HostBridge) consumeEventsOnce(ctx context.Context, client *http.Client, onWANChange func()) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/v1/events", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	scanner := bufio.NewScanner(resp.Body)
	var eventName string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if isWANUpEvent(eventName, raw) {
				onWANChange()
			}
		}
	}
}

func isWANUpEvent(eventName, rawJSON string) bool {
	var ev struct {
		Type    string `json:"type"`
		Up      *bool  `json:"up"`
		Payload struct {
			Up *bool `json:"up"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &ev); err != nil {
		return eventName == "wan_changed"
	}
	kind := ev.Type
	if kind == "" {
		kind = eventName
	}
	if kind != "wan_changed" {
		return false
	}
	if ev.Payload.Up != nil && !*ev.Payload.Up {
		return false
	}
	if ev.Up != nil && !*ev.Up {
		return false
	}
	return true
}
