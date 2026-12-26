# 星云 MAX 双 WAN IPv6 分流（NAT66）

[![ZTEPlus Plugin](https://img.shields.io/badge/ZTEPlus-RPKG%20v1.2-blue)](https://github.com/MiohalationM/zteplus)
[![Arch](https://img.shields.io/badge/arch-arm64-green)](#)
[![License](https://img.shields.io/badge/license-GPL--3.0-orange)](LICENSE)

专为 **中兴星云 MAX（ZXSLC SR1010）** 双 WAN 场景实测优化的 ZTEPlus 社区插件，用于解决双 WAN 第二出口（WAN2 / 5G CPE 等）的 **IPv6 出站分流与 NAT66 伪装** 问题，并提供内置原生管理界面、严格三态互斥设备策略与原厂 `V6LanBindWan` 误打标 Bug 自动防护。

> **测试范围声明**：本插件仅在 **中兴星云 MAX（ZXSLC SR1010，原厂固件 `V1.0.0.2B7.8000`）** 上完成实机全模式验证，其他中兴双 WAN 机型未实测。本插件仅提供 **IPv6 出站分流（NAT66）**，不包含 WAN2 公网 IPv6 入站直连。

---

## v2.0.0 核心亮点

- **原生管理界面（「打开界面」& 侧边栏菜单）**：接入 ZTEPlus 官方 UI SDK（自动同步亮暗主题、自适应高度、Unix Socket 零端口冲突），「配置」弹窗回归极简（仅保留侧边栏/自启动等宿主选项），所有策略配置与实时观测集中于独立界面。
- **三态严格互斥设备策略**：统一设备列表为每台设备提供 **`跟随原厂` / `固定 WAN1` / `固定 WAN2`** 三态分段按钮，前端点击自动互斥、后端校验严格防冲突；支持按名称/IP/MAC 搜索、按出口筛选，并清晰标注原厂 WAN2 绑定与 WAN1 白名单覆盖状态。
- **实时分流与 NAT66 观测**：直观展示自动探测的 WAN1/WAN2 接口与 fwmark、WAN2 公网 IPv6 状态、每台设备的实时 `mangle` 分流包数/字节数、插件兜底与原厂 `nat66_post` 伪装计数，以及可折叠的底层 `ip6tables` 诊断视图。
- **事件驱动 + 15 秒巡检**：订阅 ZTEPlus `wan_changed` 事件快速响应双 WAN 重拨，并向面板卡片和 MCP 上报脱敏实时摘要。
- **自动迁移 v1.0.0 配置**：从 v1.0.0 升级时自动读取原有 `config.txt` 并迁移至持久化 `config.json`。

---

## 为什么需要本插件？（中兴星云 MAX 原厂固件双 WAN IPv6 缺陷说明）

在 **中兴星云 MAX（SR1010，固件 `V1.0.0.2B7.8000`）** 实测双 WAN（如主宽带 WAN1 + 5G CPE WAN2）时，原厂固件存在三处 IPv6 缺陷：

1. **「设备绑定」模式触发原厂无条件误打标 Bug**：
   在原厂后台保存「设备绑定」后，系统会向 `ip6tables -t mangle V6LanBindWan` 写入**不带任何匹配条件的裸规则**：
   ```text
   -A V6LanBindWan -j MARK --set-xmark 0x3/0xff
   ```
   导致**全屋所有设备**的 IPv6 流量全部被强制打标送往 WAN2，主宽带 IPv6 整体中断。
   - **插件防护**：开启「自动清理原厂 V6LanBindWan 无条件误打标 Bug」后，巡检仅精准删除无任何匹配条件（无 `-s` / `-m` / `-i` / `-o`）的裸规则，不影响正常条件规则，对无此 Bug 固件自动跳过。
2. **「端口绑定」与跨出口设备缺少通用 WAN2 NAT66 伪装**：
   原厂 `nat66_post` 仅针对固定 ULA 网段伪装，局域网设备若携带主宽带分配的 GUA 地址被路由至 WAN2，会因源地址不匹配被运营商丢弃。
   - **插件修复**：在独立链 `ZTEPLUS_PLUG_DW6_N` 中为经 WAN2 出站且带 WAN2 fwmark 的 IPv6 流量补齐 `MASQUERADE` 伪装，不修改原厂 `nat66_post`。
3. **「负载均衡」模式仅覆盖 IPv4，且同网口下多设备难以区分出口**：
   例如 NAS 与专用容器共用同一 LAN 网口时，端口绑定会把 NAS 一起切走导致主宽带 IPv6 DDNS 入站中断。
   - **插件解决**：通过每设备三态互斥策略，把 NAS 设为「固定 WAN1」（最高优先级白名单），把需要走第二出口的设备设为「固定 WAN2」，任意双 WAN 模式下精准分流。

---

## 安装与升级

1. 打开 ZTEPlus 面板 → **插件中心** → **探索市场**，搜索 `星云 MAX 双 WAN IPv6` 一键安装；或从本仓库 [Releases](https://github.com/kongjue/zteplus-plugin-dualwan-ipv6/releases/latest) 下载 `dualwan-ipv6-arm64.rpkg` 与 `dualwan-ipv6.pub` 本地上传安装。
2. 启动插件后，点击 **「打开界面」** 或左侧菜单 **「双 WAN IPv6」** 即可进行可视化配置与实时监控。

---

## 安全与宿主合规

- 纯 Go 标准库零外部依赖实现，采用 `entry_mode: "xz_runtime"` 压缩存储（约 2.1 MiB）与 Unix Domain Socket 零端口通信。
- 严格遵循 ZTEPlus 插件规范：仅操作独立命名空间链 `ZTEPLUS_PLUG_DW6_M` / `ZTEPLUS_PLUG_DW6_N` / `ZTEPLUS_PLUG_DW6_F`，绝不修改全局 `ip_forward` 或原厂 `nat66_post`；停用或卸载时自动清理全部自定义规则。
- 遵循 GPL-3.0 开源协议，安装包由发布者 Ed25519 私钥签名并附带 `dualwan-ipv6.pub` 公钥可供离线校验。
