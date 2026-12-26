# 星云 MAX 双 WAN IPv6 分流（NAT66） · ZTEPlus 插件

[![ZTEPlus Plugin](https://img.shields.io/badge/ZTEPlus-RPKG%20v1-blue)](https://github.com/MiohalationM/zteplus)
[![Arch](https://img.shields.io/badge/arch-any-brightgreen)](#)
[![License](https://img.shields.io/badge/license-GPL--3.0-orange)](LICENSE)

> **适用范围与实测声明**
> - **已实测机型**：中兴星云 MAX（`ZXSLC SR1010`，固件 `V1.0.0.2B7.8000`），WAN1 主宽带 + WAN2 副宽带 / 5G CPE 双 WAN 环境。
> - **其他机型说明**：**目前仅在星云 MAX 实测，其他中兴双 WAN 机型尚未实测。** 脚本已实现从内核 `ip -6 rule` 自动探测 WAN1 / WAN2 网卡与策略路由标记（不写死 `nbif1` 或 `0x3`），理论上可用于同类中兴双 WAN 固件，但不同型号的规则行为可能存在差异，请先做好原厂冷备再启用。
> - **能力边界**：本插件解决 **WAN2 IPv6 出站分流（NAT66）**，不改变运营商侧的公网 IPv6 主动入站限制，也不修改原厂固件或全局 `ip_forward`。

---

## 为什么需要这个插件？（中兴星云 MAX 原厂双 WAN IPv6 实测问题）

在星云 MAX（`SR1010 V1.0.0.2B7.8000`）双 WAN 环境下实测发现，原厂固件的 IPv6 双 WAN 存在 **3 个典型问题**：

### 1. 原厂 Bug：保存「设备绑定」时 `V6LanBindWan` 写入无条件打标规则导致全屋 IPv6 断网
在原厂管理页开启「绑定模式 → 设备绑定」并勾选需要走 WAN2 的设备后：
- IPv4 侧 `V4PolicyRoute` 会正确生成带源 IP 匹配的规则（如 `-s 192.0.2.20/32 -j MARK --set-xmark 0x3/0xff`）；
- **但 IPv6 侧的 `ip6tables -t mangle V6LanBindWan` 却会错误写入没有任何匹配条件（无 `-s`、无 `-m physdev`、无 `-m mac`）的裸规则：**
  ```text
  -A V6LanBindWan -j MARK --set-xmark 0x3/0xff
  ```
  （每绑定一台设备还会重复写入一条！）这会导致局域网内**所有持有 WAN1 公网 IPv6 地址的设备**全被强制标往 WAN2 出口，由于源地址与 WAN2 运营商不匹配而被上游丢包，造成**全屋主出口 IPv6 瞬间断网**。

### 2. 原厂缺失：WAN2 出口缺少通用 NAT66 伪装
中兴双 WAN 固件通常仅将 **WAN1 的 IPv6 前缀**下发给局域网，原厂 `nat66_post` 也仅对特定 ULA 网段（如 `fdxx:.../64`）做了出口 `MASQUERADE`。因此：
- 在「设备绑定」或「端口绑定」模式下，未手动配置 ULA 的普通设备（手机、电脑、容器）一旦被路由到 WAN2，仍携带 WAN1 运营商的源 IPv6 地址出站，直接超时无法访问 IPv6。

### 3. 端口绑定误伤同口主出口设备 & 负载均衡未覆盖 IPv6
- **端口绑定模式**：原厂按物理网口（`physdev-in ethX`）整口打标去 WAN2。若同一网口下既有需要走 WAN2 的容器/终端、又有依赖 WAN1 公网 IPv6 直连入站的 NAS，NAS 会被一并切走导致外网直连失效。
- **负载均衡模式**：原厂 1:1 负载均衡（`CONNMARK`）仅作用于 IPv4，IPv6 默认全部走 WAN1。

---

## 插件核心能力

1. **全模式双栈一致（设备绑定 / 端口绑定 / 负载均衡）**
   - **设备绑定模式**：自动跟随原厂 `V4PolicyRoute` 已绑定设备，将其 IPv6 按 MAC 同步分流至 WAN2 + NAT66，未绑定设备保持走 WAN1，实现 **IPv4 + IPv6 双栈一致**；
   - **端口绑定模式**：自动在 `POSTROUTING` 为所有经 WAN2 出站且带 WAN2 标记的 IPv6 流量补齐 `MASQUERADE`（NAT66），普通设备无需手配 ULA 即可直通 WAN2 IPv6；
   - **负载均衡模式**：通过「始终走 WAN2 IPv6 的设备」名单，确保指定设备/容器在负载均衡下依然稳定使用 WAN2 IPv6。
2. **精准修复原厂 `V6LanBindWan` Bug（零副作用）**
   - 每 15 秒轻量巡检一次，仅精准删除无任何匹配条件的裸 `-A V6LanBindWan -j MARK --set-xmark <WAN2_MARK>/0xff` 规则；绝不改动正常的端口绑定规则，在无此 Bug 的固件上自动跳过。
3. **最高优先级「WAN1 主出口白名单」**
   - 可直接在 ZTEPlus 面板点选 NAS 等设备加入白名单：即使切换到「端口绑定（共用同一 LAN 口）」，白名单设备仍强制保持走 WAN1，保障主宽带公网 IPv6 外网直连不断线。
4. **严格隔离与安全清理**
   - 仅使用插件专属链 `ZTEPLUS_PLUG_DW6_M` / `ZTEPLUS_PLUG_DW6_N` / `ZTEPLUS_PLUG_DW6_F`；
   - 尊重原厂 `0xfe/0xff` 断网禁止标记；
   - 可选为手配 ULA 的专用容器启用 `FORWARD` 防回落保护；
   - 插件停止或卸载时自动清理全部自定义规则，零残留。

---

## 安装与使用

### 方式一：通过 ZTEPlus 社区插件市场（推荐）
1. 打开 ZTEPlus 控制台 → **扩展插件 → 社区插件市场**；
2. 在「网络与互联」分类中搜索 **`星云 MAX 双 WAN IPv6`** 或直接粘贴本仓库地址安装；
3. 打开插件 **配置**，按需勾选设备白名单（例如把 NAS 选入「始终保留走 WAN1 IPv6 的设备」），保存并启动即可。

### 方式二：手动下载 `.rpkg` 本地导入
前往本仓库 [Releases](https://github.com/kongjue/zteplus-plugin-dualwan-ipv6/releases) 下载最新 `dualwan-ipv6-any.rpkg`（及可选验签公钥 `dualwan-ipv6.pub`），在 ZTEPlus「扩展插件 → 导入本地插件」上传安装。

---

## 搭配建议

- 推荐同时升级到 **ZTEPlus `v2.3.2+`** 并启用「DNS 优选 → 双 WAN 分口 DNS 策略」：
  - WAN2 绑定设备实现 **IPv4 + IPv6 + DNS 三位一体全走 WAN2**，拿 WAN2 运营商本地最优 CDN；
  - WAN1 主出口设备（如 NAS）保持 **IPv4 + IPv6 + DNS 全走 WAN1**，外网直连稳如泰山。

---

## 开源许可

本项目采用 [GPL-3.0](LICENSE) 开源许可。本项目为社区独立插件，与中兴通讯（ZTE）无任何官方关联。
