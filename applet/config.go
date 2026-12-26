package applet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	macRE   = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
	ifaceRE = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,15}$`)
	ulaRE   = regexp.MustCompile(`^fd[0-9a-f]{2}:[0-9a-f]{1,4}:[0-9a-f]{1,4}::[1-9a-f][0-9a-f]{0,3}$`)
)

// Config holds the persistent user settings for dualwan-ipv6.
type Config struct {
	Manager           Policy   `json:"manager"`
	FollowStockBind   bool     `json:"follow_stock_bind"`
	CleanV6Bug        bool     `json:"clean_v6_bug"`
	Wan2IfaceOverride string   `json:"wan2_iface_override"`
	Wan2Devices       []string `json:"wan2_devices"`
	Wan1Devices       []string `json:"wan1_devices"`
	ExtraWan2Macs     []string `json:"extra_wan2_macs"`
	StrictULA         string   `json:"strict_ula"`
}

func DefaultConfig() Config {
	return Config{
		Manager: Policy{Mode: "stock", Ratio: 50}, FollowStockBind: true,
		CleanV6Bug:    true,
		Wan2Devices:   []string{},
		Wan1Devices:   []string{},
		ExtraWan2Macs: []string{},
	}
}

func NormalizeMAC(raw string) (string, bool) {
	m := strings.ToLower(strings.TrimSpace(raw))
	m = strings.ReplaceAll(m, "-", ":")
	if !macRE.MatchString(m) || m == "00:00:00:00:00:00" || m == "ff:ff:ff:ff:ff:ff" {
		return "", false
	}
	return m, true
}

func extractMACList(raw string) []string {
	replacer := strings.NewReplacer("[", "\n", "]", "\n", "\"", "\n", ",", "\n", ";", "\n", " ", "\n", "\t", "\n", "\r", "\n")
	parts := strings.Split(replacer.Replace(raw), "\n")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if m, ok := NormalizeMAC(p); ok && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}

func normalizeMACSlice(in []string) ([]string, error) {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		m, ok := NormalizeMAC(trimmed)
		if !ok {
			return nil, fmt.Errorf("无效的 MAC 地址：%s", trimmed)
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ValidateAndNormalize enforces field formats and strict mutual exclusion
// between Wan1Devices and (Wan2Devices U ExtraWan2Macs).
func (c *Config) ValidateAndNormalize() error {
	c.Wan2IfaceOverride = strings.TrimSpace(c.Wan2IfaceOverride)
	if c.Wan2IfaceOverride != "" && !ifaceRE.MatchString(c.Wan2IfaceOverride) {
		return fmt.Errorf("无效的 WAN2 网卡名：%s", c.Wan2IfaceOverride)
	}
	c.StrictULA = strings.ToLower(strings.TrimSpace(c.StrictULA))
	if c.StrictULA != "" && !ulaRE.MatchString(c.StrictULA) {
		return fmt.Errorf("无效的 ULA 地址（应形如 fdxx:xxxx:xxxx::249，不带 /128）：%s", c.StrictULA)
	}

	var err error
	if c.Wan1Devices, err = normalizeMACSlice(c.Wan1Devices); err != nil {
		return err
	}
	if c.Wan2Devices, err = normalizeMACSlice(c.Wan2Devices); err != nil {
		return err
	}
	if c.ExtraWan2Macs, err = normalizeMACSlice(c.ExtraWan2Macs); err != nil {
		return err
	}

	// Deduplicate ExtraWan2Macs against Wan2Devices cleanly.
	w2Set := make(map[string]bool, len(c.Wan2Devices))
	for _, m := range c.Wan2Devices {
		w2Set[m] = true
	}
	dedupExtra := make([]string, 0, len(c.ExtraWan2Macs))
	for _, m := range c.ExtraWan2Macs {
		if !w2Set[m] {
			dedupExtra = append(dedupExtra, m)
		}
	}
	c.ExtraWan2Macs = dedupExtra

	// Enforce strict mutual exclusion between WAN1 and WAN2 lists.
	w1Set := make(map[string]bool, len(c.Wan1Devices))
	for _, m := range c.Wan1Devices {
		w1Set[m] = true
	}
	var conflicts []string
	for _, m := range c.Wan2Devices {
		if w1Set[m] {
			conflicts = append(conflicts, m)
		}
	}
	for _, m := range c.ExtraWan2Macs {
		if w1Set[m] {
			conflicts = append(conflicts, m)
		}
	}
	if len(conflicts) > 0 {
		return fmt.Errorf("配置互斥冲突：设备 %s 同时出现在 WAN1 与 WAN2 列表中，请仅保留一侧", strings.Join(conflicts, ", "))
	}
	return c.Manager.normalize(c)
}

func LoadConfig(dataDir, legacyConfigDir string) (Config, error) {
	cfgPath := filepath.Join(dataDir, "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err == nil {
		cfg := DefaultConfig()
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return DefaultConfig(), fmt.Errorf("解析配置文件失败: %w", err)
		}
		if err := cfg.ValidateAndNormalize(); err != nil {
			// Heal legacy conflict by prioritizing WAN1 if corrupted on disk.
			cfg = healConflicts(cfg)
			if err := cfg.ValidateAndNormalize(); err != nil {
				return DefaultConfig(), err
			}
		}
		return cfg, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return DefaultConfig(), err
	}

	// Seamless one-time migration from v1.0.0 config.txt if present.
	cfg := DefaultConfig()
	if legacyConfigDir != "" {
		if legacyRaw, lerr := os.ReadFile(filepath.Join(legacyConfigDir, "config.txt")); lerr == nil {
			cfg = parseLegacyConfigTxt(string(legacyRaw))
			cfg = healConflicts(cfg)
			if err := cfg.ValidateAndNormalize(); err != nil {
				return DefaultConfig(), err
			}
			_ = SaveConfig(dataDir, cfg)
			return cfg, nil
		}
	}
	return cfg, nil
}

func healConflicts(cfg Config) Config {
	w1, _ := normalizeMACSlice(cfg.Wan1Devices)
	w2, _ := normalizeMACSlice(cfg.Wan2Devices)
	ex, _ := normalizeMACSlice(cfg.ExtraWan2Macs)
	w1Set := make(map[string]bool, len(w1))
	for _, m := range w1 {
		w1Set[m] = true
	}
	var cleanW2, cleanEx []string
	for _, m := range w2 {
		if !w1Set[m] {
			cleanW2 = append(cleanW2, m)
		}
	}
	for _, m := range ex {
		if !w1Set[m] && !slices.Contains(cleanW2, m) {
			cleanEx = append(cleanEx, m)
		}
	}
	cfg.Wan1Devices = w1
	cfg.Wan2Devices = cleanW2
	cfg.ExtraWan2Macs = cleanEx
	_ = cfg.ValidateAndNormalize()
	return cfg
}

func parseLegacyConfigTxt(body string) Config {
	cfg := DefaultConfig()
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "FOLLOW_STOCK_BIND":
			cfg.FollowStockBind = !strings.EqualFold(v, "false")
		case "CLEAN_V6_BUG":
			cfg.CleanV6Bug = !strings.EqualFold(v, "false")
		case "WAN2_IFACE_OVERRIDE":
			if ifaceRE.MatchString(v) {
				cfg.Wan2IfaceOverride = v
			}
		case "STRICT_ULA":
			lv := strings.ToLower(v)
			if ulaRE.MatchString(lv) {
				cfg.StrictULA = lv
			}
		case "WAN1_DEVICES":
			cfg.Wan1Devices = extractMACList(v)
		case "WAN2_DEVICES":
			cfg.Wan2Devices = extractMACList(v)
		case "EXTRA_WAN2_MACS":
			cfg.ExtraWan2Macs = extractMACList(v)
		}
	}
	return cfg
}

func SaveConfig(dataDir string, cfg Config) error {
	if err := cfg.ValidateAndNormalize(); err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(dataDir, ".config.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dataDir, "config.json"))
}
