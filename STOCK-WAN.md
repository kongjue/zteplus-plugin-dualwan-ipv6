# SR1010 双 WAN 本地服务调查

适用范围为本次实机的原厂固件 V1.0.0.2B7.8000。仅做只读观察。没有将其他机型的写入方式移植到此固件。

## 回读路径

| 读取位置 | 观测结果 | 插件用途 |
| --- | --- | --- |
| `sendcmd 1 dualwan_mgr show` | 主线 DEV.IP.IF2、副线 DEV.IP.IF3，均在线 | 确定角色，避免依赖路由行顺序 |
| `sendcmd 1 ipif_mgr show ipif` | 主线 ppp0、副线 nbif1 | 只取 IF_ID 和 IFName，交叉核对网卡 |
| `ip -4 rule show` 和 `ip -6 rule show` | 两种协议的主、副线低字节标记分别为 2、3 | 动态提取标记与路由表 |
| 原厂 dualWan、IPInterface | Enable、IPv6Enable 分别记录两个开关 | 区分关停和未就绪 |
| 原厂 SecWan、EthLink、Brport | 副线使用 DEV.ETH.IF2，LAN1 桥端口下层为 DEV.ETH.IF99 | 记录本机映射，不假设其他机型或换口后也相同 |

`dualwan_mgr show` 输出的 `dualwan config` 在 WAN2 在线时也为 0，不能用它代替 Enable。副线标签实测为 `SecWanLink]`。链路在线不保证 IPv6 或互联网可达。

## 写入边界

本机 dualwan_mgr 的帮助仅列出 show，sec_wan 仅列出 showall。ipif_mgr 的 reset 作用于 IP 接口，帮助没有声明它能建立双 WAN 端口映射。DB 命令帮助也没有承诺设置一个字段会重建接口、桥和转发策略。未尝试这些写操作。当前物理开关继续使用原厂页面的登录会话。

要验证新的本地控制接口，需要能说明其适用固件、完整操作及回滚语义的厂商文档或可复现的同型号实现。核验时需同时检查主线、桥成员、副线接口、两族策略路由、独立 IPv6 设置、绑定与真实终端出口。仅有配置回读变化不代表切换成功。
