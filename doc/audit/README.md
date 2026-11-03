# WebScreen 1.4.0 审计报告索引与修复对照

本目录是 1.4.0 升级前做的**源码审计**（基线 `git HEAD fd319d3`，审计期间未改业务代码），
以及审计发现到实际修复的对照关系。审计的目标不是「列出问题」，而是驱动后面的稳定性与 UI 改造。

| 报告 | 范围 | 规模 |
| --- | --- | --- |
| [`01-go-webservice.md`](01-go-webservice.md) | `webservice/**`、`utils/**`（WebRTC 会话、设备注册表、认证、生命周期） | 940 行，2×P0 / 12×P1 / 15×P2 |
| [`02-scrcpy-agent.md`](02-scrcpy-agent.md) | `sdriver/**`、`streamAgent/**`、`linuxRecorder/**`（scrcpy 协议、驱动、Agent） | 642 行，2×P0 / 12×P1 / 22×P2 |
| [`03-frontend.md`](03-frontend.md) | `public/**`（三个页面、12 个脚本、3 份样式） | 894 行，2×P0 / 8×P1 / 23×P2 |
| [`04-android-fnpack-ci.md`](04-android-fnpack-ci.md) | `app/**`、`fnpack/**`、`.github/**`、`docker/**`、相关文档 | 980 行，3×P0 / 14×P1 / 18×P2 |
| [`05-reference-projects.md`](05-reference-projects.md) | scrcpy / ws-scrcpy-web / QtScrcpy / stf / gnirehtet 能力对比与差距 | 746 行，48 个已核实来源 URL |

> 行号均以 `git show HEAD:<path> | nl -ba` 可复核。审计期间并发落地的稳定性改动在
> `01`/`02` 报告的「附录 B」中单独标注，未混入基线结论。

---

## P0 修复对照

| 报告 | 问题 | 状态 | 修复位置 |
| --- | --- | --- | --- |
| 01 | 解锁记录 `UnlockAttemptRecords` 无锁并发读写可致进程 fatal | ✅ 已修 | `webservice/handleUnlock.go`（`unlockMu` + 定期裁剪） |
| 01 | 默认空 PIN + `CheckOrigin` 全放行 → 任意网页可接管设备 | ✅ 已修 | `main.go`（首启随机 PIN / `-no-auth` 显式关闭）、`webservice/jwt.go`（持久随机密钥）、`webservice/webmaster.go`（`allowedOrigin` 同源校验）、`webservice/bootstrap.go` |
| 02 | `parseGetClipboardEvent` 缺长度校验，1 字节控制消息在 Pion goroutine 中 panic | ✅ 已修 | `streamAgent/eventParser.go` + `streamAgent/agent.go`（`HandleEvent` 增加 recover 兜底） |
| 02 | 无读超时 / 无帧监测，卡死后 `Alive()` 仍为 true，永久黑屏无自愈 | ✅ 已修 | `webservice/supervisor.go`（视频停滞 6s → PLI → 重建 Agent，指数退避 + 熔断）、`streamAgent/agent.go`（帧计数/最后帧时间）、`webservice/session.go`（`video_age_ms`） |
| 04 | 升级静默失效（`upgrade_init` 空、`upgrade_callback` 只 chmod 不拉起） | ✅ 已修 | `fnpack/cmd/upgrade_init`、`fnpack/cmd/upgrade_callback` |
| 04 | 兜底 `pkill -f` 因 argv 是 `./webscreen` 永不命中 | ✅ 已修 | `fnpack/cmd/main`（改为按端口找 PID + PID 文件）、`fnpack/cmd/uninstall_init` |
| 04 | Docker `PIN=DISABLED` 被当 `-pin` 传入 → 启动即崩、无限重启 | ✅ 已修 | `docker/full/entrypoint.sh`、`docker/lite/Dockerfile`、`docker-compose.yml` |

## 主要 P1 修复对照

| 报告 | 问题 | 状态 | 修复位置 |
| --- | --- | --- | --- |
| 01 | 第 5 个观众覆盖 receipt 并被旧回调误删 | ✅ 已修 | `webservice/webRTCManager.go`（上限拒绝 + 唯一 receipt + `expected` 身份校验） |
| 01 | 失败/刷新路径 PeerConnection 泄漏 | ✅ 已修 | 同上（`negotiated` defer close；`RemoveSubscriber` 始终关闭该会话的 PC） |
| 01 | 浏览器刷新后 Agent 空转、名额泄漏 | ✅ 已修 | `webservice/handleScreen.go`（WS 关闭即释放）、`webRTCManager.go` |
| 01 | 孤儿 Agent 竞态 | ✅ 已修 | `webRTCManager.go`（per-device `CreateMu` + 双重检查 + 丢弃时 `Close`） |
| 01 | Agent 死亡无检测 | ✅ 已修 | `webservice/supervisor.go` |
| 01 | JWT 密钥可预测（`time.Now().String()`） | ✅ 已修 | `webservice/bootstrap.go`（持久化随机密钥，重启不掉线） |
| 01 | PIN 爆破无有效防护 | ✅ 已修 | `handleUnlock.go`（互斥 + 5 次锁定 10 分钟 + 恒定时间比较） |
| 01 | ADB 轮询持全局锁执行无超时命令 | ✅ 已修 | `webservice/android/adbmanager.go`（15s 超时 + 锁外预取硬件信息） |
| 01 | Wi-Fi 自动重连缺失 | ✅ 已修 | `adbmanager.go`（`autoReconnectLoop`，20s 间隔 / 45s 退避 / 尊重用户主动断开） |
| 02 | 控制通道按 5 字节 header 解析导致 ACK_CLIPBOARD/UHID_OUTPUT 失步 | ✅ 已修（真机验证） | `sdriver/scrcpy/transferFrame.go` |
| 02 | `Close()` 不杀 scrcpy 子进程、不回收阻塞 goroutine | ✅ 已修 | `sdriver/scrcpy/local.go` + `local_groups_unix.go`（进程组 kill）、`streamAgent/*`（`done` 取消） |
| 02 | 固定 `scid=00000000` + 固定端口 27183，第二台设备无法并发 | ✅ 已修 | `sdriver/scrcpy/driver.go`（`newSCID()` + 动态端口） |
| 02 | 音频 EOF 直接 `markDead` 杀掉整个会话 | ✅ 已修 | `driver.go`（`markAudioDead` 独立状态）、`transferFrame.go`（跳过 OpusHead 配置帧） |
| 03 | 无线设备 `device_port` 类型不匹配导致串流必失败 | ✅ 已修 | `public/**`（前端下发字符串） |
| 03 | 设备名/日志 `innerHTML` 拼接导致存储型 XSS | ✅ 已修 | `public/**`（统一 `textContent` 渲染） |
| 03 | 重连不释放旧 PC/WS/定时器、无断线检测 | ✅ 已修 | `public/**`（幂等 start、资源清理、指数退避重连） |
| 04 | Android 15/16 前台服务与开机自启崩溃 | ✅ 已修（未真机验证） | `app/src/main/java/com/webscreen/app/WebScreenService.kt` 等 |
| 04 | `RootShell` 先读后判超时导致永久阻塞 | ✅ 已修（未真机验证） | `app/src/main/java/com/webscreen/app/RootShell.kt` |
| 04 | APK 用 `/proc` 轮询判断服务状态 | ✅ 已修（未真机验证） | `ServerState.kt` / `WebScreenService.kt` / `HttpProbe.kt`（改为 healthz 判定） |
| 04 | FPK 无 PIN、日志截断且无轮转 | ✅ 已修 | `fnpack/cmd/main`、`utils/logfile.go`（服务侧原地轮转） |

## 采纳自参考项目的机制

| 来源 | 机制 | 落地 |
| --- | --- | --- |
| DeviceFarmer/stf | 设备所有权（owner + reservation + release） | `webservice/control.go`：`multi / single（租约 45s + 15s 心跳）/ readonly`，服务端强制 |
| ws-scrcpy-web | 视频停滞看门狗 + 关键帧/会话重置 | `webservice/supervisor.go`（PLI 轻量恢复 → Agent 重建 → 退避熔断） |
| ws-scrcpy-web | 流诊断计数与摘要 | `streamAgent` 帧/Bytes/错误计数 + `/api/status`、`/api/diagnostics` |
| scrcpy / QtScrcpy | 设备操作与文件推送 | `/api/device/ops/*`、`/api/files/*`（上传/下载/重命名/删除/安装 APK） |
| scrcpy 5.0.1 | 虚拟显示与指定应用启动 | `new_display` 参数修正 + `TYPE_START_APP` 控制消息（真机验证） |

---

## 已知未修 / 保留限制（如实记录，未在交付中夸大）

| 问题 | 原因 | 后续建议 |
| --- | --- | --- |
| 混合编码器（同一设备 Chrome 用 H264、Safari 用 H265 同时看）仍会互相影响 | Track 按设备共享，编码器变化会重建共享 Track | 按 codec 分组 broadcaster；需评估设备端多编码器实例开销 |
| AV 同步：`UseLocalTimestamp=false` 时音频永远用本地时钟，与设备 PTS 原点不同 | 需要统一时间基线与抖动缓冲设计，改动风险高 | 专项做时间戳对齐 + 延迟测量 |
| `CanUHID` 恒为 true，设备不支持时点 HID 可能杀流 | 需要在会话建立时探测 `/dev/uhid` 与 controller 能力 | 增加能力探测与前端置灰 |
| 多窗口（一设备多路虚拟显示） | 每窗口需独立 scrcpy 实例，架构改造大 | 见 `doc/virtual-display-feasibility.md` §3.5b |
| FLAG_SECURE 窗口采集 | 协议层无通用方案 | 仅提供检测提示，不做承诺 |
| P2 级：设备注册表持久化非原子、`Rescan` 可能打断串流、SPS/IDR 缓存竞态、LinearBuffer 边界、死代码（`webSocketManager.go`、`sdriver/dummy`、`sunshine`、未使用的 jar） | 优先级低于稳定性主链路 | 后续清理（已在本目录记录行号） |
