# 参考项目对比研究：scrcpy、ws-scrcpy-web、QtScrcpy、stf、gnirehtet

> 研究对象：WebScreen（Go + Pion WebRTC 的浏览器版 scrcpy 服务端）
> 代码基线：`fd319d3` + 抓取时的**未提交工作树**（含 `supervisor.go`、`health.go`、`session.go`、`apiSystem.go`、`apiFiles.go`、`apiDeviceOps.go` 等并行改动）
> 工作树快照：2026-11-03 15:15（UTC+8）；该仓库仍在演进，落地状态以代码为准
> 报告范围：能力对比、差距分析、可借鉴机制、许可证合规；不替代逐行代码审计。

---

## 0. 结论速览

- **WebScreen 在“实时画面”这条主线上并不落后**：WebRTC/UDP 传输、浏览器零安装、单设备最多 4 路观众、UHID 键鼠/手柄、多指触控、双向剪贴板、虚拟键盘、受控端黑屏，这些组合是五个参考项目里没有任何一个同时具备的。scrcpy 是单机 CLI，QtScrcpy 是 Qt 桌面端，ws-scrcpy-web 走 WebSocket + WebCodecs，stf 走 minicap JPEG + minitouch，gnirehtet 与投屏无关。
- **真正的差距不在“能不能看”，而在“能不能管、能不能恢复、能不能说清楚为什么坏”**：
  1. **会话治理**：没有单控制者/只读/控制权交接（stf 有完整模型，WebScreen 是“谁连上谁都能点”，最多 4 人同时控制）。
  2. **故障恢复（已补一半）**：工作树里已有 `agentSupervisor`（2s 巡检、6s 判 STALLED、先请求关键帧、下一巡检仍无帧则重建 Agent、2s→60s 指数退避、5 次后冷却 2 分钟）；但**浏览器侧重连/ICE restart 仍未接**，页面刷新会拿新 receipt、旧会话不续传。
  3. **设备操作（有契约、缺实现）**：`doc/api.md` 已定义 `/api/files/*` 与 `/api/device/ops/*`，路由已注册，但 `apiFiles.go` / `apiDeviceOps.go` 的实现全部返回 **501 Not Implemented**；录屏连路由都没有。
  4. **多设备工作台**：有设备列表和热插拔，但没有分组/批量操作（QtScrcpy 的 GroupController、stf 的 groups 都值得参考）。
  5. **诊断可见性（后端已补、前端未接）**：`/healthz`、`/api/status`、`/api/diagnostics`、`/api/session/stats` 已在 `apiSystem.go`/`session.go` 落地，字段覆盖设备/会话/管线/恢复/错误/状态迁移；但 `public/` 里对 `/api/status`、`/api/diagnostics`、`/api/session/stats` 的引用数为 **0**，前端诊断面板尚未接入。
- **最值得借鉴的 5 个机制**（详见 §6；括号内为当前落地状态）：
  1. stf 的“设备所有权 + 预约号 + invite/kick/release”模型，落成 WebScreen 的**租约式单控制者/只读/交接**（未落地）；
  2. ws-scrcpy-web 的**视频停滞看门狗 + `TYPE_RESET_VIDEO` 关键帧恢复**（服务端已落地：`supervisor.go`；浏览器侧看门狗未落地）；
  3. ws-scrcpy-web 的**流诊断计数器与 stream summary 日志**（计数器/API 已落地：`agent.go` + `apiSystem.go`；stream summary 日志与前端面板未落地）；
  4. scrcpy/QtScrcpy/ws-scrcpy-web 的**设备操作层**：`adb push`/`adb install` + `TYPE_SCAN_FILE` + 文件管理 UI（契约与路由已落地，实现为 501 占位）；
  5. stf/gnirehtet 的**事件驱动设备监控**（ADB `track-devices`）叠加 QtScrcpy 的**分组广播**，补齐 NAS 多设备场景（未落地）。

---

## 1. 研究方法与证据分级

### 1.1 方法

1. 阅读 WebScreen 仓库源码与文档，建立“现状基线”（§2）；
2. 通过 GitHub API 获取五个项目的元数据（默认分支、许可证、语言、最近提交）；
3. 抓取各项目 README、`doc/`、关键源码文件（不是只看 README）；
4. 交叉核对：README 声称的能力，尽量在源码/文档中找到对应实现；找不到的标为“未确认”，不写成“有”或“没有”。

> 注：抓取期间 WebScreen 仓库的工作树正被并行工作流修改（新增 `supervisor.go`、`health.go`、`session.go`、`apiSystem.go` 等）。本报告的“WebScreen 现状”以 **2026-11-03 15:15（UTC+8）的工作树**为准；外部项目资料以当日 GitHub 内容为准。交付前如工作树继续变化，请以代码复核 §2、§4、§5 的结论。

### 1.2 证据等级

| 等级 | 含义 |
|---|---|
| **A** | 直接读到源码或官方文档中的明确实现/选项 |
| **B** | 官方 README/文档明确描述，但未逐行核对实现 |
| **C** | 由相邻证据推断（文中会写“分析”），不是资料原文 |
| **?** | 未能确认，列入 §9 |

除特别标注外，§3 的项目介绍与 §4 的对比表默认基于 A/B 级证据；推断性结论会显式写“（分析）”。

### 1.3 抓取到的项目元数据（2026-11-03）

| 项目 | 默认分支 | HEAD 时间 | Star | 主语言 | 许可证（GitHub API） |
|---|---|---|---|---|---|
| Genymobile/scrcpy | master | 2026-11-02 | 153,882 | C | Apache-2.0 |
| bilbospocketses/ws-scrcpy-web | main | 2026-11-02 | 81 | TypeScript | GPL-3.0 |
| barry-ran/QtScrcpy | dev | 2026-10-15 | 32,697 | C++ | Apache-2.0 |
| DeviceFarmer/stf | master | 2026-11-02 | 4,641 | TypeScript | NOASSERTION（LICENSE 文件为 Apache-2.0） |
| Genymobile/gnirehtet | master | 2024-08-11 | 8,033 | Java | Apache-2.0 |

> Star 数仅用于量级参考，会随时间变化。

---

## 2. WebScreen 现状基线（代码证据）

### 2.1 架构

```
Android 设备
  └─ scrcpy-server v5.0.1（内嵌 jar，adbd 或 app_process 拉起）
       ├─ video socket ─┐
       ├─ audio socket ─┼─ Go sdriver（scrcpy driver / linux driver）
       └─ control socket┘        │
                                 ▼
                        streamAgent.Agent（RTP 打包、PTS、stats）
                                 │
                                 ▼
                  webservice.WebRTCManager（Pion，按 deviceIdentifier 广播）
                                 │
                                 ▼
                 浏览器（原生 JS + <video> + DataChannel 控制）
```

- 入口：`main.go`，`-local-root` 切换“手机自托管、无 adb”模式（`utils.SetLocalRootMode`）；`-no-auth` 显式关闭鉴权；默认首次运行生成随机 6 位 PIN 并持久化；`-logfile` 带轮转。
- 传输：Pion WebRTC；视频 H.264/H.265，音频 Opus；控制走两条 DataChannel（ordered/unordered），复用 scrcpy 控制消息编号。
- 设备管理：`webservice/android/adbmanager.go`，2 秒轮询 `adb devices -l`，维护状态机、自定义名称、USB/WiFi 合并（`HardwareID`）、事件环形缓冲（500 条）、JSON 落盘。
- 会话：`WebRTCManager.broadcasters` 按 `deviceIdentifier` 复用同一个 `Agent`，每个观众一个 `PeerConnection`，`MAX_CLIENTS_PER_DEVICE = 4`；**参数一致时同一 Agent 共享编码器，任一观众改 codec/码率会重建 Agent（其余观众瞬断）**。`session.go` 提供只读的 `DeviceStreamSnapshot`/`SessionSnapshot`。
- 服务治理：`health.go` 维护 `STOPPED/STARTING/RUNNING/DEGRADED/RECOVERING/STOPPING/ERROR` 状态机、组件健康、错误去重与状态迁移；`supervisor.go` 每 2s 巡检管线，`STALLED`（6s 无帧）先请求关键帧、下一巡检仍无帧则重建 Agent，退避 2s→60s、最多 5 次、随后冷却 2 分钟。
- API：`doc/api.md`（v1.4.0）定义 `/healthz`、`/api/status`、`/api/diagnostics`、`/api/session/stats`、`/api/session/keyframe`、`/api/files/*`、`/api/device/ops/*`；其中文件与设备操作的实现目前是 501 占位。
- 前端：`public/` 通过 `//go:embed` 打进二进制；`console.html` 设备台 + `screen.html` 串流页；能力脚本在 `public/static/capabilities/`；**尚未消费 `/api/status`、`/api/diagnostics`、`/api/session/stats`**。

### 2.2 已实现能力（按代码确认）

| 能力 | 证据 |
|---|---|
| 多设备列表、USB/WiFi 区分、授权状态提示 | `webservice/apiADB.go`、`webservice/android/adbmanager.go` |
| 设备重命名（持久化） | `POST /api/adb/device/name`；`persistedState` 落盘 |
| 热插拔（2s 轮询）与事件日志 | `adbmanager.poll()`、`/api/adb/events` |
| USB 重新扫描、无线添加/断开/重连/移除 | `apiADB.go` 全部路由 |
| 视频/音频/控制 | `sdriver/scrcpy/driver.go`、`streamAgent/` |
| H.264/H.265 与浏览器 SDP 能力协商 | `webservice/handleScreen.go`（H.265 不被 SDP 支持时回退 H.264） |
| 编码器列表、码率/分辨率/帧率/编码参数 | `sdriver/scrcpy/config.go`、`driver.go` |
| 多指触控（含压力） | `public/static/capabilities/touch.js`、`sdriver/scrcpy/control.go` |
| UHID 鼠标/键盘/手柄/音量 | `public/static/capabilities/uhid_*.js`、`SendUHIDCreate/Input/Destroy` |
| 虚拟键盘（UHID，多行，可锁屏输入） | `uhid_keyboard.js`，README 第 4 节 |
| 剪贴板双向 | 设备→浏览器自动写（`connect.js` 0x17）；浏览器→设备按钮（`clipboard.js`） |
| 受控端黑屏（写 sysfs backlight，需 root） | `webservice/handleBacklight.go` |
| 关键帧/重置视频 | `TYPE_RESET_VIDEO = 17`；`ScrcpyDriver.RequestIDR` + `LastIDR/PPS/SPS` 缓存 + 2s 节流；前端 `0x63` 与 `POST /api/session/keyframe` 均可触发 |
| 自动恢复（服务端） | `supervisor.go`：STALLED→先 PLIRequest 一次→下个 tick 仍 STALLED 则 RebuildAgent；退避/上限/冷却；重建计数进 `/api/diagnostics` |
| 健康与状态 | `/healthz`（200/503）、`/api/status`（状态机、组件、设备/会话/管线/恢复计数、warnings） |
| 诊断数据（后端） | `/api/diagnostics`（build/config/runtime/devices/pipelines/sessions/errors/transitions/ADB events）、`POST /api/session/stats`（等待浏览器 getStats 上报，当前前端 0 引用） |
| 虚拟显示（部分） | `config.go` 的 `new_display`/`resolution` 选项；`driver.go` 拼接参数 |
| 单设备多观众 | `MAX_CLIENTS_PER_DEVICE = 4`；参数一致时共享同一 Agent/编码器 |
| 默认认证 | 首次运行生成随机 6 位 PIN 并持久化；`-no-auth` 显式关闭；JWT + Cookie；运行时改 PIN |
| 中/英/日 UI | `public/static/i18n.js` |
| 双部署 | fpk（NAS/ADB）与 APK（root，`app_process` + 抽象 socket） |
| 文件/APK/截图/设备操作 | 路由与 `doc/api.md` 契约已就绪，但 `apiFiles.go`/`apiDeviceOps.go` 全部返回 501（尚未实现） |

### 2.3 已发现但尚未“产品化”的代码/配置

这些不是“没有实现”，而是“实现了但没接出来/没接对”，在差距分析里按“低成本补齐”处理：

1. **诊断后端完整、前端零接入**：`apiSystem.go`/`session.go` 已提供 `/api/status`、`/api/diagnostics`、`/api/session/stats`、`/api/session/keyframe`；但 `public/` 对这些路径的引用数为 0，浏览器既不展示诊断，也不上报 `getStats()`（`ClientStats` 目前没有真实数据来源）。
2. **文件/APK/截图/设备操作是 501 占位**：`apiFiles.go`（list/upload/download/rename/delete/install-apk）与 `apiDeviceOps.go`（key/rotate/volume/screenshot/screen-state/info）路由已注册、`doc/api.md` v1.4.0 契约已写，但处理函数全部 `c.JSON(501, ...)`；录屏（record）连路由都没有。
3. **虚拟显示的 DPI 参数错误**：`driver.go` 把 `resolution + "/" + max_fps` 传给 `new_display`。scrcpy 的格式是 `WxH[/DPI]`，即这里把帧率（如 120）当成了 DPI。若设备/系统支持，显示会建出来，但密度不对；且没有 `start_app`、`display_id`、flex、resize 等配套。
4. **控制消息缺口**：`TYPE_SET_DISPLAY_POWER(10)`、`TYPE_START_APP(16)` 在 `messages.go` 里有常量但 `SendEvent` 没有对应分支；`TYPE_RESIZE_DISPLAY(21)`、`TYPE_SCAN_FILE(22)` 尚未定义。黑屏走 sysfs 背光，而不是 scrcpy 的 display power。
5. **旧版 scrcpy-server 残留**：`sdriver/scrcpy/bin/` 同时打包了 v4.0、v4.1、v5.0.1 三个 jar（2.2 MB），代码只 embed v5.0.1；另外两个是死重量，也会让“到底跑的是哪个版本”更难排查。
6. **硬编码 H.264 profile**：`driver.go` 根据 SDP 的 `profile-level-id` 强制写 `profile=1/2/8`，这正是 README 里“自定义设备 MediaCodec 0x80001001 崩溃，需手动设 `profile=1`”的根因；scrcpy 默认不强制 profile。
7. **没有控制权模型**：`/api/session/*` 只按 PIN 鉴权，没有 owner/role/lease；任一订阅者的 DataChannel 事件都会进 `Agent.HandleEvent`，4 个观众可以同时操作。
8. **浏览器侧没有重连/ICE restart**：`doc/api.md` §6 明确“WS 关闭即释放订阅、最后一个订阅者离开即关 Agent、重连得到新 receipt、旧 Track 不复用”；`connect.js` 没有 `restartIce()`，`handleScreen.go` 只在 `Failed/Closed` 时结束会话。`supervisor` 只重建 Agent，不重建 PeerConnection。
9. **没有发送端背压/丢帧策略**：`ServeVideoStream` 把每个 RTP 包直接 `WriteRTP`；`pruneVideoFrame.go` 只裁剪 SEI/AUD，不做队列长度控制。浏览器侧变慢时，WebRTC 的 UDP 特性会把问题表现为延迟上升或丢包，而不是服务端内存暴涨（这点比 ws-scrcpy-web 的 WebSocket 好），但仍缺少“主动降档/请求关键帧”的闭环。前端唯一的主动请求是 `connect.js` 在 `webrtc_metainfo` 后 2 秒检查一次宽高比，不匹配才发一次 `0x63`；**没有周期性看门狗**。

---

## 3. 五个参考项目

### 3.1 scrcpy（Genymobile）

**定位**：Android 投屏/控制的“参考实现”与协议事实标准。客户端 C + SDL2 + FFmpeg，设备端是 Java 写的 `scrcpy-server`（dex/jar，通过 `app_process` 以 `shell` 身份运行，不需要 root）。

**技术栈**：C（客户端）、Java（服务端）、FFmpeg（解码/录制）、SDL2（窗口/输入）、Meson + Gradle。

**许可证**：Apache-2.0（仓库根 `LICENSE`，无 `NOTICE` 文件）。

**核心能力**（均见官方文档）：

| 维度 | 内容 |
|---|---|
| 传输 | 视频/音频/控制三个独立 socket；默认 `adb reverse`（电脑监听、设备回连），可 `--force-adb-forward`；`scid` 区分同设备多实例；客户端/服务端版本必须精确一致（当前 v5.0.1） |
| 视频 | H.264/H.265/AV1/VP8/VP9；`--max-size`、`--max-fps`、`--video-bit-rate`（默认 8 Mbps）、`--video-codec-options`、`--video-encoder`、`--list-encoders`；编码失败自动降分辨率（`--no-downsize-on-error` 可关）；`--print-fps` |
| 音频 | Android 11+ 默认开启；Opus 默认，支持 AAC/FLAC/raw；`--audio-source=output/playback/mic/...`；音频失败不影响视频（除非 `--require-audio`） |
| 控制 | 键鼠注入、`--no-control` 只读、`--keyboard=uhid/aoa`、`--mouse=uhid/aoa`、`--gamepad=uhid/aoa`；OTG 模式完全不用 adb |
| 虚拟显示 | `--new-display[=WxH[/DPI]]`、`--flex-display`、`--display-id`、`--start-app`、`--display-ime-policy`、`--no-vd-system-decorations`、`--no-vd-destroy-content` |
| 设备侧 | `--turn-screen-off`（display power，不需 root）、`--stay-awake`、`--keep-active`、`--screen-off-timeout`、`--show-touches`、`--power-off-on-close` |
| 文件 | 拖拽 APK 安装；拖拽普通文件 `adb push` 到 `--push-target`（默认 `/sdcard/Download/`），推完发 `TYPE_SCAN_FILE` 让媒体库刷新 |
| 剪贴板 | 双向自动同步；`--no-clipboard-autosync`；`--legacy-paste` |
| 录制 | `--record=file.mp4/mkv/opus/flac/wav`；时间戳取自设备，录制不受网络抖动影响；`--time-limit`、`--no-playback`、`--no-window` |
| 其它 | 摄像头（Android 12+）、V4L2 webcam、裁剪/旋转/角度、多显示器选择、硬件解码回退 |

**协议要点**（对本项目最重要）：

- 连接顺序：video → audio → control，每个 socket 可单独关闭；
- 视频流：先 4 字节 codec id，再按需发 12 字节 **session packet**（旋转/尺寸变化，含 `client resized` 标志），随后是 12 字节帧头的媒体包（`media/config/keyframe` 标志 + 61 位 PTS + 32 位长度）；
- 控制消息（client → device）编号 0–22：`0 INJECT_KEYCODE`、`2 INJECT_TOUCH_EVENT`、`9 SET_CLIPBOARD`、`10 SET_DISPLAY_POWER`、`11 ROTATE_DEVICE`、`12–14 UHID_CREATE/INPUT/DESTROY`、`15 OPEN_HARD_KEYBOARD_SETTINGS`、`16 START_APP`、`17 RESET_VIDEO`、`18–20 CAMERA_*`、`21 RESIZE_DISPLAY`、`22 SCAN_FILE`；
- 设备消息（device → client）：`0 CLIPBOARD`、`1 ACK_CLIPBOARD`、`2 UHID_OUTPUT`；
- 服务端有 `raw_stream`、`send_frame_meta=false` 等“裸流”选项，方便第三方复用。

**对 WebScreen 的意义**：WebScreen 直接内嵌 v5.0.1 的 server，等于把协议兼容性外包给了上游；代价是**升级必须同步**（`config.go` 里的注释已经踩过坑）。这也意味着 scrcpy 每新增一个控制消息（`START_APP`、`RESIZE_DISPLAY`、`SCAN_FILE`），WebScreen 只要补一个发送函数就能获得能力，成本很低。

---

### 3.2 ws-scrcpy-web（bilbospocketses）

**定位**：ws-scrcpy 的“精神续作”，自托管的浏览器投屏/控制台，强调“无需客户端安装”。仓库 2026-04 创建，活跃开发中（README 里能看到 Docker 镜像迁移、服务模式、签名发布等工程化内容）。

**技术栈**：Node.js ≥ 24、TypeScript；服务端把 scrcpy 的 video/audio/control 三个 TCP socket 用 **1 字节通道前缀**复用到单条 WebSocket；浏览器端用 **WebCodecs** 解码 H.264/H.265/AV1/VP8/VP9 与 Opus/AAC/FLAC/PCM；SQLite 存设备标签/设置；Rust launcher 负责 Windows/Linux 安装、服务、托盘、自更新。

**许可证**：**GPL-3.0-only**（`package.json` 的 `license` 字段为 `GPL-3.0-only`）；上游 NetrisTV/ws-scrcpy 是 MIT，仓库有 `THIRD-PARTY-NOTICES.md` 保留 MIT 与 scrcpy Apache-2.0 声明。

**核心能力**：

| 维度 | 内容 |
|---|---|
| 设备 | 设备卡片、按用户持久化的设备标签、mDNS + TCP 5555 双通道扫描、手动添加、断开、休眠/唤醒（服务端轮询 + WebSocket 推送状态） |
| 串流 | 弹窗式（native `<dialog>`）单路串流；多编解码自动选择与编码器下拉；D-pad/Touch 双输入模式；指针锁定 UHID 鼠标；UHID 键盘；滚轮；多指触摸 |
| 文件 | 文件浏览器：面包屑、排序、类型图标、多选/批量、拖拽上传、下载进度、删除确认、客户端过滤；服务端走 `FilePushReader` / `FileListing` 通道 |
| Shell | xterm.js 远程 ADB shell，关闭确认、Escape/backdrop 拦截 |
| 诊断 | 工具栏 FPS/分辨率/编码器快捷统计；`Stats` 浮层（FPS、码率、分辨率、编解码器、编码器）；`StreamDiagnostics` 计数器（config/keyframe/frame、首帧时间、总字节、丢弃数）；会话结束打印 `stream summary` |
| 恢复 | `refreshStream()` 原地重建会话；WebSocket 2s 重连（`BaseDeviceTracker`）；浏览器解码看门狗 5s；服务端 8s 无 config 触发 `TYPE_RESET_VIDEO`（最多 3 次）；`closingWatchdog` 处理 CLOSING 卡死；`StreamCongestion` 拥塞丢弃 |
| 分发 | Docker、Windows MSI、Linux AppImage、公共 `WsScrcpy.startStream()` API 与 `embed.html` |

**它踩过的坑（对 WebScreen 极有价值，见 `docs/TECHNICAL_GUIDE.md` §25）**：

1. **锁屏黑屏**：Android 在 keyguard 下给的是黑帧，帧率正常、每帧约 13 字节；必须向设备查询 `awake/locked` 并给用户提示，而不是误判为解码器坏了。
2. **关键帧稀缺**：实测 24 秒内 h264 只有 1 个关键帧、h265/av1/vp9 也只有 2 个；`i-frame-interval` 并不可靠。恢复手段是 `TYPE_RESET_VIDEO`（约 +180 ms 拿到新 config + 关键帧）。
3. **没有 config packet**：redroid 13 上 x86_64 的 5/8 个会话、arm64 的 6/6 个会话会出现“有媒体帧、无 SPS/PPS/IDR”，只能靠 reset video 恢复；服务端与浏览器两侧都要有看门狗。
4. **关闭的观众仍占住设备**：WebSocket 半关闭（FIN 无 close frame）时 `ws` 不设 close 定时器，可能 4 分钟不释放设备，下一个观众看到黑屏；用 5s CLOSING 看门狗强制 `terminate()`。
5. **不读 socket 导致无限积压**：实测 3 秒积压 12.5 MB；`StreamCongestion` 用 4 MiB/1 MiB 双水位，拥塞时丢视频/音频，恢复时等关键帧。

**对 WebScreen 的意义**：它是“浏览器端 scrcpy”最接近的同类，但架构选择（WebSocket + WebCodecs）与 WebScreen（WebRTC + 原生 `<video>`）不同。**它的工程经验（看门狗、诊断、拥塞、设备占用）比它的代码更值得借鉴**；代码本身是 GPL-3.0，复制需谨慎（§8）。

---

### 3.3 QtScrcpy（barry-ran）

**定位**：Qt/C++ 的桌面多设备工作台，长期是国内使用量最大的 scrcpy GUI 之一；作者另有一个商业化产品 QuickMirror（README 中说明），但 QtScrcpy 本身保持 Apache-2.0 开源。

**技术栈**：C++ / Qt5（qmake 或 CMake）、FFmpeg（解码/录制）、OpenGL 渲染；核心逻辑在子模块 `QtScrcpyCore`（`device/controller`、`decoder`、`recorder`、`filehandler`）。

**许可证**：Apache-2.0；但运行时链接 FFmpeg 动态库，FFmpeg 的 LGPL/GPL 义务需单独遵守（见 §8）。

**核心能力**：

| 维度 | 内容 |
|---|---|
| 多设备 | 设备列表 + 每台设备独立窗口；可同时启动多台；“停止所有服务”；无线连接（先获取设备 IP、启动 adbd，再连接） |
| 分组控制 | `GroupController` 单例，把鼠标/滚轮/键盘、返回/Home/Menu/电源/音量、剪贴板、文件推送、APK 安装、截图广播到所有已启动设备；`isHost` 跳过本机 |
| 输入 | 键鼠映射脚本（JSON，`keymap/` 目录，内置和平精英/抖音等）；自定义按键、摇杆模式；多指触摸 |
| 显示 | 高级显示选项：主屏/已有 display id/新建虚拟显示、虚拟尺寸与 DPI、裁剪、flex（随窗口缩放）、IME policy、系统装饰、关闭时销毁内容、start app、keep active |
| 录制/截图 | 录制 MP4/MKV（可选后台录制、本地码率/分辨率/格式/路径）；截图保存 PNG |
| 文件 | 拖拽 APK 安装；拖拽文件推送到设备（`pushFilePath`） |
| 其它 | 自动息屏（`setDisplayPower`）、窗口置顶、全屏、快捷键丰富、命令行 adb（不支持阻塞命令）、sndcpy 音频（Android 10+，README 明确“不推荐”） |
| 缺失 | 无 UHID（`ControlMsg` 只有 scroll/clipboard/display power/rotate 等，未见 UHID 消息）；无文件夹浏览；无设备重命名；无只读/控制权概念；无自动重连；热插拔以“刷新设备列表”为主（自动检测未确认） |

**对 WebScreen 的意义**：**“多设备工作台 + 分组广播”的最佳参照**。它的分组控制实现非常朴素：一个 `GroupController` 持有一组 serial，每个动作遍历设备调用同名方法；对 WebScreen 来说，这等价于在 `WebRTCManager` 之上加一个 `DeviceGroup`，把“安装/推送/截图/黑屏/重启”按组 fan-out。它的虚拟显示参数面板（`dialog.cpp` 的 `initAdvancedDisplayUi`）也正好是 WebScreen 该补的 UI 形态。

---

### 3.4 stf（DeviceFarmer）

**定位**：大规模 Android 设备农场（Smartphone Test Farm），面向团队/实验室的设备管理、预约、分区、远程调试。不是“投屏工具”，而是“设备资产 + 会话治理平台”。

**技术栈**：Node.js/TypeScript、Express 5、RethinkDB（设备/用户/分组存储）、ZeroMQ + protobuf（服务间消息）、adbkit、minicap（JPEG 屏幕流）、minitouch（多点触控）、minirev（反向端口转发）；每台设备一个独立 worker 进程（`lib/units/device` 的 syrup 依赖树），前端 `res/app` 为 React。

**许可证**：Apache-2.0（`LICENSE` 保留 CyberAgent/OpenSTF/Orange SA 版权）；GitHub API 显示 `NOASSERTION`，但文件正文是 Apache-2.0。

**核心能力**：

| 维度 | 内容 |
|---|---|
| 设备仓库 | `devices` 表以 serial 为主键，字段含 `present/ready/using/owner/status/notes/provider/group`；设备列表可按型号、系统、运营商、分组、使用人等查询；离线/未授权/拔出状态可见 |
| 会话治理 | **单控制者**：设备有 `owner`（含 `email`、`reservationId`）；`ControlPage` 里 `readOnly = watching \|\| !device.using`，非 owner 只能看；`group.invite` 取得控制权、`group.kick` 强制收回、`releaseDevice` 释放；API 提供 reserve/release |
| 隔离/鉴权 | `lib/units/websocket/device-access.ts` 对每条设备命令做所有权/会话校验（`joined/released/update/snapshot`），并用 wire 通知优先于数据库写入，避免“旧行授权新会话” |
| 设备功能 | 截图（Screenshots 面板）、文件浏览器（列表/下载）、拖拽 APK 安装并启动、shell、logcat、浏览器、反向端口转发、Chrome remote debug、`adb connect` 远程调试、账户/电池/硬件信息 |
| 多窗口 | 每台设备可 `window.open` 独立弹窗（standalone），带窗口几何记忆 |
| 组织 | groups / partition / booking（设备组、分区、预约时段）、用户与 ADB key 管理、Prometheus 指标、`stf doctor` 安装诊断 CLI |
| 缺失 | 无音频；无录屏；无虚拟显示；无 UHID（用 minitouch）；无文件上传（协议只有 `FileSystemList/Get`）；无虚拟键盘；画质只有启动时的 `--screen-jpeg-quality`（默认 80），不能会话中调整 |

**对 WebScreen 的意义**：**会话治理与设备注册表的教科书**。WebScreen 已经有“设备注册表”的雏形（serial、hardware_id、name、status、last_seen、events、持久化），缺的是 `owner/role/lease/using` 这几个字段和它们对应的状态机。注意：**不要照搬它的 RethinkDB/ZeroMQ/多进程**，那是为几百台设备/多租户准备的，对 NAS 单二进制是负担。

---

### 3.5 gnirehtet（Genymobile）

**定位**：Android 反向网络共享（reverse tethering）——让手机通过 USB 使用电脑的网络。与投屏无直接关系，任务里也说明“关系不大”，主要看它的 ADB/隧道机制。

**技术栈**：Android 端 Java（`VpnService` + TUN）；中继端两套实现：Java 与 Rust（推荐 Rust，CPU/内存更低）；通过 `adb reverse localabstract:gnirehtet tcp:31416` 把设备上的本地抽象 socket 映射到电脑上的 relay。

**许可证**：Apache-2.0；README 明确“不再活跃维护，只修构建类大问题”；当前 v2.5.1；仅 TCP/UDP over IPv4，不支持 IPv6。

**核心能力**：

| 维度 | 内容 |
|---|---|
| 隧道 | 设备 `VpnService` 建 TUN，应用流量写入 `LocalSocket("gnirehtet")`；该 socket 由 `adb reverse` 接到电脑 relay；relay 代理解析 IPv4/TCP/UDP 并转发到真实网络 |
| 无 root | 设备端不需要 root，电脑端也不需要；首次运行弹 VPN 授权 |
| 设备监控 | Rust relay 用 ADB host 协议（127.0.0.1:5037）的 `track-devices` 监听设备列表变化，`autorun` 对新插入设备自动启动；`adb_monitor.rs` 自己解析 4 字节十六进制长度前缀的协议帧 |
| 重连 | `PersistentRelayTunnel` 包装 `RelayTunnel`：send/receive 失败就 `invalidateTunnel` 并重建，直到 stop；`RelayTunnel.connect()` 先读 relay 发来的 client id，以便“端口在、relay 没起”时立刻失败而不是假连接 |
| 部署 | 单二进制（Rust）+ APK；`gnirehtet run/autorun/relay` |

**对 WebScreen 的意义**：
- **`track-devices` 比 2 秒轮询更及时**：WebScreen 的 `adbmanager.poll()` 每 2 秒全量 `adb devices -l`，插拔/授权最多延迟 2 秒；可以叠加一个 `track-devices` 长连接（断线自动重连 + 轮询兜底），把“插入即出现”做到亚秒级。
- **“隧道失效自动重建”模式**可直接套到 scrcpy 的 socket 会话上：video/audio/control 三个连接任一断开，不是让整个 Agent 死掉，而是按退避重建并触发一次 `RESET_VIDEO`。
- **不要引入 VpnService/网络转发**：与投屏无关，且 IPv6 不支持、项目已停维护。

---

## 4. 逐项能力对比总表

> 图例：**是** = 有明确实现/文档；**部分** = 有条件/只覆盖一半/需要额外配置；**否** = 未发现；**未确认** = 资料不足，见 §9。
> “单控制者/只读/交接”对桌面单机项目（scrcpy、QtScrcpy）标“是（天然单用户）”仅表示没有多用户并发问题，不代表有仲裁机制。

| # | 功能 | scrcpy | ws-scrcpy-web | QtScrcpy | stf | WebScreen 现状 |
|---|---|---|---|---|---|---|
| 1 | 多设备管理 | 部分（一进程一台，多开实例） | 是（列表/标签/扫描/断开） | 是（列表 + 多窗口） | 是（设备仓库/分组/预约） | 是（ADB Manager + 硬件 ID 合并） |
| 2 | 设备重命名 | 否（标题为设备名） | 是（按用户持久化标签） | 否（未发现） | 部分（notes 备注，非改名） | 是（持久化自定义名） |
| 3 | 热插拔 | 否（无监听/列表） | 是（DeviceTracker） | 部分（手动刷新为主） | 是（track-devices） | 是（2s 轮询 + 事件） |
| 4 | 文件上传/下载 | 部分（仅 push，无下载） | 是（上传/下载/删除/批量） | 部分（仅 push，无下载） | 部分（仅下载，无上传） | 否（路由+契约已有，实现 501） |
| 5 | APK 安装 | 是（拖拽） | 否 | 是（拖拽） | 是（拖拽 + 启动） | 否（`install-apk` 501） |
| 6 | 文件夹浏览 | 否 | 是 | 否 | 是 | 否（`files/list` 501） |
| 7 | 录屏 | 是（MP4/MKV/opus/flac/wav） | 否 | 是（MP4/MKV，可后台） | 否 | 否 |
| 8 | 截图 | 否（未见内建） | 否 | 是 | 是 | 否（`ops/screenshot` 501） |
| 9 | 虚拟显示/多窗口 | 是（new-display/flex/display-id/IME/start-app） | 部分（仅 displayId；弹窗式单路） | 是（全套 + start app） | 否（多窗口仅浏览器弹窗） | 部分（new_display 配置；DPI 参数错误；无 start-app/flex/resize；多窗口否） |
| 10 | 单控制者模式 | 是（天然单用户） | 否 | 是（天然单用户） | 是（owner + reservation） | 否（≤4 观众均可注入） |
| 11 | 只读模式 | 是（--no-control） | 否 | 否 | 是（watching / 非 owner） | 否 |
| 12 | 控制权交接 | 否 | 否 | 否 | 是（invite/kick/release） | 否 |
| 13 | 连接恢复 | 否（重启进程） | 部分（流刷新 + 双侧看门狗 + reset video + WS 重连） | 否（重启服务） | 部分（流重连状态 + 心跳） | 部分（服务端 supervisor 6s 判停/PLI/重建/退避已落地；浏览器重连、ICE restart、会话续传未接） |
| 14 | 画质自适应 | 部分（启动参数 + 编码失败降分辨率） | 部分（拥塞丢弃，不是质量调节） | 部分（启动参数） | 部分（JPEG 质量启动时固定） | 部分（启动时按 SDP 设上限；运行期无） |
| 15 | 编码器回退 | 是（列编码器/自动降分辨率/硬解回退） | 是（编解码器与编码器智能选择 + 音频编码器回退） | 部分（编码器预设；自动回退未确认） | 否（minicap 按 ABI 预编译） | 部分（H.265→H.264；编码器列表；失败不自动换） |
| 16 | 诊断面板 | 部分（日志 + --print-fps） | 是（统计浮层 + StreamDiagnostics + 流摘要） | 部分（日志/FPS 计数，面板未确认） | 部分（Info/Dashboard/Logcat/Metrics/doctor） | 部分（`/api/status`+`/api/diagnostics`+session stats 后端完整；前端面板未接） |
| 17 | 剪贴板 | 是（双向自动） | 是（双向） | 是（双向 + 快捷键） | 是（双向） | 是（双向；设备→浏览器自动） |
| 18 | 虚拟键盘 | 否 | 否 | 否 | 否 | 是（UHID 五行键盘） |
| 19 | UHID | 是（键盘/鼠标/手柄） | 是（键盘/鼠标） | 否（ControlMsg 未见 UHID） | 否（minitouch） | 是（键盘/鼠标/手柄/音量） |
| 20 | 多指触摸 | 是（SDL fingerID；鼠标单指 + 虚拟双指） | 是 | 是（README 明确） | 是（minitouch） | 是（pointerId + 压力） |
| 21 | 音频 | 是（Android 11+，Opus/AAC/FLAC/raw，多音源） | 是（Opus/AAC/FLAC/PCM via WebCodecs） | 部分（sndcpy，Android 10+，不推荐） | 否 | 是（Opus over WebRTC） |
| 22 | 摄像头/麦克风 | 是（camera/V4L2/audio-source） | 否 | 否 | 否 | 否 |
| 23 | 无线/OTG | 是（TCP/IP + OTG） | 部分（无线 ADB） | 是（无线 ADB，需先启动 adbd） | 是（adb connect/远程调试） | 部分（无线 ADB；OTG 否） |
| 24 | 多观众并发 | 否（单窗口） | 部分（多客户端未确认；有“旧会话占设备”问题） | 否 | 是（只读观察者） | 是（≤4 订阅者，共享编码器） |
| 25 | 设备分组/批量操作 | 否 | 否 | 是（GroupController 广播） | 是（groups/partition/booking） | 否 |
| 26 | 隐私黑屏 | 是（--turn-screen-off，无需 root） | 否 | 是（自动息屏/display power） | 否 | 是（sysfs 背光，需 root） |
| 27 | 部署形态 | 桌面 CLI | Node 服务 + 浏览器（Win/Linux/Docker） | Qt 桌面 | 服务端集群 + 浏览器 | Go 单二进制 + fpk/APK + WebRTC |

### 4.1 表外补充：WebScreen 的差异化优势

这些是参考项目普遍没有、或做得不如 WebScreen 的：

| 能力 | 说明 |
|---|---|
| WebRTC/UDP 传输 | 相比 ws-scrcpy-web 的 WebSocket（TCP 队头阻塞）和 stf 的 JPEG 流，天然更适合弱网/高帧率；浏览器原生 `<video>` 解码，兼容性取决于 H.264/H.265 支持 |
| 单设备多观众 | 4 路订阅者共享同一 Agent/编码器（参数一致时）；stf 只有“一个控制者 + 若干只读观察者”，ws-scrcpy-web 没有明确的多观众模型 |
| 浏览器零安装 | 与 ws-scrcpy-web 相同；优于 scrcpy/QtScrcpy |
| 双部署 | NAS（adb 多设备）与已 root 手机自托管（`-local-root`，无 adb）在同一份 Go 代码里；参考项目没有对应形态 |
| 受控端黑屏 | 侧边栏一键，离开页面自动恢复；scrcpy 的 `--turn-screen-off` 是启动参数/快捷键，QtScrcpy 是每设备按钮，stf 没有 |
| 虚拟键盘 | 通过 UHID 在浏览器里弹出，可输入锁屏密码；五个项目都没有 |
| 中日英 UI | 参考项目多为英文/中文单语 |
| 服务状态机/健康检查 | `/healthz` + `/api/status` + 组件/错误/状态迁移；scrcpy、QtScrcpy、ws-scrcpy-web 都没有“服务级健康”概念（stf 有 Prometheus 指标，但没到单机自托管场景） |
| 服务端自动恢复 | `supervisor.go` 的 STALLED→PLI→重建→退避→冷却，参考项目里只有 ws-scrcpy-web 做了类似的流级看门狗 |
| 默认安全 | 首次运行生成随机 PIN（而不是默认无 PIN），`-no-auth` 必须显式选择；ws-scrcpy-web/stf 有账号体系，scrcpy/QtScrcpy 无远程鉴权 |
| WebRTC 传输层 | WebRTC 协议本身有 TWCC/拥塞控制的空间，不需要自己实现 `StreamCongestion` 那样的应用层丢弃；但当前代码只注册了 Pion 默认拦截器，是否启用发送端带宽估计/主动降档未确认（见 §9） |

---

## 5. 差距分析

### 5.1 功能差距（按“用户可感知价值 / 实现成本”排序）

#### P0：不做会持续被问、且成本可控

| 差距 | 为什么重要 | 参考实现 | 建议做法 |
|---|---|---|---|
| **诊断前端面板**（后端已完成） | `/api/status`、`/api/diagnostics`、`/api/session/stats` 字段齐全，但 `public/` 零引用；用户仍看不到“为什么黑屏/卡顿” | ws-scrcpy-web 的 `StreamDiagnostics` + `Stats` 浮层；stf 的 Info/Logcat | 前端订阅 `/api/status`（1–2s 轮询或 SSE）+ 折叠诊断页（设备/管线/会话/错误/迁移）；`screen.js` 把 `getStats()` 摘要 `POST /api/session/stats`；会话结束打一行 `stream summary`（首帧、帧数、字节、IDR、最后错误） |
| **浏览器侧恢复**（服务端已完成一半） | `supervisor` 已能重建 Agent，但浏览器 WS 断开/刷新会拿新 receipt、旧 Track 不复用；ICE failed 无自动重连 | ws-scrcpy-web 的 `BaseDeviceTracker` 2s 重连 + `refreshStream()`；gnirehtet 的 `PersistentRelayTunnel` | `connect.js` 监听 `iceconnectionstatechange`：`disconnected` 先等 2s，`failed` 则 `restartIce()` 或重建 PC 并复用 `device_identifier`；信令 WS 断开指数退避重连；UI 显示 `RECONNECTING` 与原因；与 `/api/status` 的 `RECOVERING` 对齐 |
| **单控制者/只读/交接** | 多人看同一台 NAS 设备时，现在谁都能点，容易互相抢；审计/演示场景需要只读 | stf 的 owner/reservation/kick + `device-access.ts` | 在 `DeviceBroadcaster`/`DeviceSession` 上加 `Owner subscriberID`、`Role(controller/viewer)`、`LeaseUntil`；控制事件只有 owner 能进 `Agent.HandleEvent`；`POST /api/device/{id}/control`（acquire/release/kick）+ `transfer`；交接通过 DataChannel 广播 `role_changed`；服务端必须强制，不能只靠前端隐藏按钮 |
| **文件/APK/截图实现**（路由/契约已有） | `apiFiles.go`/`apiDeviceOps.go` 全部 501；NAS 场景“装 APK、拉日志、截图”是高频操作 | scrcpy 拖拽 push + `SCAN_FILE`；QtScrcpy 拖拽安装；ws-scrcpy-web 文件管理器；stf 下载/截图 | 实现 `DeviceOps`（adb：`push/pull/install/screencap`；local-root：`su -c`）；推送后发 `TYPE_SCAN_FILE(22)`；前端文件管理器 + 截图按钮；路径越界/符号链接/`..` 校验；安装 APK 显式确认；所有操作记审计日志 |

#### P1：形成差异化/工作台体验

| 差距 | 参考 | 建议 |
|---|---|---|
| **虚拟显示不完整** | scrcpy、QtScrcpy 的完整参数面板 | 修正 `new_display` 的 DPI 拼接（`WxH/DPI`，DPI 可用用户输入或默认 160/240）；补 `display_id`、`start_app`（16）、`resize_display`（21）、flex（需配合 session packet 的 client-resized 标志）；前端做“主屏/指定 display/新建虚拟显示”三选一 |
| **录屏**（截图已在 P0-4） | scrcpy `--record`；QtScrcpy 录制 | 二选一：浏览器 `MediaRecorder`（零服务端成本，但受标签页/后台限制）或服务端 MP4 mux（可靠但引入 muxer 依赖）；建议先做浏览器录制并在 UI 注明限制 |
| **分组/批量操作** | QtScrcpy `GroupController`；stf groups | 在设备台支持多选 + “批量安装/推送/截图/黑屏/重启”；服务端 `DeviceGroup` 顺序 fan-out，逐台返回结果；注意限流（同时 4 台安装可能打满 USB 带宽） |
| **热插拔事件化** | stf/gnirehtet 的 `track-devices` | 叠加 ADB host 协议 `track-devices` 长连接（断线重连 + 2s 轮询兜底）；事件里带 `usb:/transport_id`，前端即时插入卡片 |
| **编码失败回退** | scrcpy 自动降分辨率；ws-scrcpy-web 音频编码器回退 | 去掉“无条件写 profile”的逻辑，改为仅在用户显式要求时写；启动失败时按 `max_size × 0.75` 重试 1～2 次，再失败则换 `video_encoder`；把尝试过程写进诊断日志 |
| **运行时画质调节** | ws-scrcpy-web 的拥塞丢弃（应用层）；WebRTC GCC（传输层） | 明确限制：scrcpy 协议没有“改码率”控制消息，运行期只能 (a) 重开会话换参数，(b) 服务端丢帧/请求关键帧，(c) 依赖 WebRTC 拥塞控制。建议做“流畅/均衡/高清”三档 + 断线重连时自动降一档；不要承诺“无感动态码率” |

#### P2：可选/长期

- 摄像头/麦克风（`--video-source=camera`、`--audio-source=mic`）——NAS 上价值有限，手机上自托管时可能有用；
- OTG 模式（完全不用 adb）——与 WebScreen 的“浏览器远程”定位冲突，优先级低；
- 多租户/审计日志/设备预约——如果 WebScreen 走向团队共享再考虑；
- 剪贴板富文本/图片、文件拖拽上传、虚拟键盘布局可选——体验增强。

### 5.2 架构差距

1. **有“会话快照”，但没有“控制权/租约”**。`session.go` 的 `DeviceStreamSnapshot`/`SessionSnapshot` 是只读诊断视图，字段里没有 owner/role/lease；`Agent.HandleEvent` 不区分谁发的。建议在 `DeviceBroadcaster` 上增加 `Owner uint32`、`Role`、`LeaseUntil`，并在控制事件入口做强制校验：
   ```
   type ControlLease struct {
       SubscriberID uint32
       Role        Role      // controller / viewer
       Until       time.Time
   }
   ```
2. **服务端恢复只到 Agent 层，没到 PeerConnection 层**。`supervisor.go` 会重建 Agent（scrcpy 会话），但 `handleScreen.go` 在 `PeerConnectionStateFailed/Closed` 时直接结束会话；`connect.js` 没有 `restartIce()`。结果是“手机端恢复了，浏览器端还得手动点重连”。建议把恢复拆成两层：Agent 层（已有）+ 传输层（ICE restart / 重建 PC / 信令重连），状态统一进 `/api/status`。
3. **设备操作层只有契约，没有实现**。`apiFiles.go`/`apiDeviceOps.go` 的路由与 `doc/api.md` 契约已经就绪，但全部 501；`sdriver/scrcpy/adb.go` 仍只有 `PushScrcpyServer`，没有通用 push/pull/install/screencap。建议抽 `DeviceOps` 接口，按 `localMode` 分派 adb / `su -c`，并复用项目里“参数用 base64/单引号包裹”的经验（`handleBacklight.go`）。
4. **多观众共享同一 Agent，但没有关键帧请求合并，也没有“参数变更隔离”**。每个观众都可触发 `PLIRequest`（`/api/session/keyframe` 也可）；虽然 `RequestIDR` 有 2s 节流与缓存 IDR，但多个观众同时请求时仍可能重复发 `RESET_VIDEO`。更关键的是 `ensureAgent` 用 `configKey` 判断：任一观众以不同 codec/码率/分辨率开流，都会 `Close()` 旧 Agent 并重建（`webRTCManager.go` 的 `existing.Alive() && oldKey == configKey` 分支），其余观众会瞬断。建议：在 `Broadcaster` 层做关键帧请求的“单飞”（single-flight）+ 结果广播；把“参数变更”限制为 owner 操作，或为不同参数单独建 broadcaster。
5. **没有“运行期配置变更”通道**。`new_display`/`resolution` 只在启动时生效；运行期改分辨率需要 `RESIZE_DISPLAY(21)`（scrcpy 5 已支持），否则只能重开会话。这决定了“画质自适应”的上限：**scrcpy 协议没有“改码率”控制消息**，不要承诺“无感动态码率”。
6. **前端与服务端状态脱节**。`/api/status` 已经能回答“服务是否在跑、哪个组件坏了、哪台设备 stalled”，但 `public/` 没有消费；控制台仍靠 `/api/device/list` + 自身状态推断。建议把 `console.js` 的设备卡状态绑定到 `/api/status.devices` 与 `/api/diagnostics.pipelines`，避免“页面显示正常、实际管线已死”。

### 5.3 与成熟项目相比“体验上”的差距

- **没有“设备不可用”的原因分层落地到 UI**：stf 区分 offline/unauthorized/present/ready/using；WebScreen 后端 `/api/status` 已有组件/警告/错误，但前端只显示徽章，缺“为什么不能点”的解释（例如“已被张三控制”“等待授权”“管线 stalled”）。
- **没有“会话摘要”**：ws-scrcpy-web 每次会话结束都打一行摘要，便于用户报障；WebScreen 有 `AgentStats` 与错误记录，但没有 summary 日志。
- **没有“首次使用引导”**：随机 PIN 提升了默认安全，但浏览器端没有“设备未授权怎么办”的分步引导（只有一条提示）。
- **没有“设备占用超时”**：WebScreen 没有 owner 概念，所以不存在“忘记释放”；一旦引入控制权，必须同时引入租约超时/心跳，否则会重蹈 ws-scrcpy-web 25.11 的覆辙。

---

## 6. 值得借鉴的机制（按优先级）

### 6.1 租约式单控制者 / 只读 / 交接（stf）

**参考**：stf 的 `devices.owner`（email + reservationId）、`ControlPage` 的 `readOnly = watching || !device.using`、`group.invite` / `group.kick` / `releaseDevice`、`device-access.ts` 的包级鉴权。

**落地建议**：

- 角色：`controller`（可注入输入、可改设备设置）、`viewer`（只看，可本地全屏/截图）、`admin`（可 kick）。
- 获取：`POST /api/device/{id}/control` 带 `ttl`（如 120s），返回 `lease_id`；同一设备已有 controller 时返回 409 + 当前持有人。
- 续租：前端每 30s 心跳；服务端 2×TTL 未续则自动释放（并广播 `control_released`）。
- 交接：`POST /api/device/{id}/control/transfer`（owner 主动）或 `kick`（admin 强制）；广播 `role_changed`。
- 鉴权：不要只在前端隐藏按钮；在 `Agent.HandleEvent` 入口检查 `session.Role` 与 `subscriberID`，否则任何人改 JS 就能控制（stf 的教训：README 明说“恶意用户理论上能控制任何设备”，WebScreen 不要重蹈）。
- 只读：viewer 仍可请求关键帧（用于自愈），但不能发触摸/按键/剪贴板写入。

**不要照搬**：stf 的 email/reservationId/group 事务全套；WebScreen 只需要“单设备租约”，不需要用户体系（PIN 已经够）。

### 6.2 视频停滞看门狗 + `RESET_VIDEO`（ws-scrcpy-web + scrcpy；服务端已落地）

**参考**：ws-scrcpy-web 的 `WebCodecsPlayer.DECODE_WATCHDOG_MS = 5s`、`ScrcpyConnection.STALL_AFTER_MS = 8s`、`KEYFRAME_REQUEST_ATTEMPTS = 3`、`KEYFRAME_RETRY_MS`；scrcpy 的 `TYPE_RESET_VIDEO(17)` 会让服务端重新出 config + 关键帧（实测 +180ms）。

**WebScreen 现状（已落地一半）**：`supervisor.go` 已经实现“2s 巡检 → 6s 无帧判 STALLED → 先 `PLIRequest()` 一次 → 下一个 tick 仍 STALLED 则 `RebuildAgent`”，带 2s→60s 指数退避、5 次上限、2 分钟冷却；`TYPE_RESET_VIDEO = 17`、`LastSPS/PPS/VPS/IDR` 缓存、2s 节流、`/api/session/keyframe` 也都在。**还缺**：浏览器侧 `requestVideoFrameCallback` 看门狗（现在 `connect.js` 只在 2s 时按宽高比发一次 `0x63`）、stream summary、以及把 `STALLED/RECOVERING` 显示到 UI。

**落地建议**：

```
每 1s 采样 AgentStats：
  if 无首帧 && 启动 > 8s          -> 重建会话（最多 3 次，指数退避）
  if 有首帧 && VideoAgeMS > 3000  -> RequestIDR(false)  （限流 2s）
  if VideoAgeMS > 8000           -> 判定 stalled：重启会话
  if 浏览器侧 requestKeyframe    -> 合并到同一 single-flight
```

前端加一个 `<video>` 的 `requestVideoFrameCallback` 看门狗（5s 无新帧 → 通过**信令 WebSocket** 发 `0x63`；`handleScreen.go` 已拦截该字节并调用 `agent.PLIRequest()`，见 209–215 行）。注意：ws-scrcpy-web 的 25.5 明确说“帧小不等于坏”，不要用“帧太小”触发重连；锁屏黑屏应该查询设备锁屏状态并提示，而不是重启流。

### 6.3 流诊断计数器 + stream summary（ws-scrcpy-web；后端已落地）

**参考**：`StreamDiagnostics.ts` 统计 `config/keyframe/frame` 数量、首包时间、总字节、丢弃数；会话结束输出 `stream summary after <ms>ms: config=… keyframe=… frame=… total=… B (first config …, first keyframe …, first frame …)`。

**WebScreen 现状（后端已落地）**：`AgentStats` 字段与 ws-scrcpy-web 几乎一一对应（`VideoFrames/VideoBytes/FirstFrameMS/VideoAgeMS/AudioFrames/ControlEvents/IDRRequests/WriteErrors/LastError`），并且已通过 `/api/status`、`/api/diagnostics`、`/api/session/stats` 暴露；`session.go` 还合并了浏览器上报的 RTT/丢包/FPS/码率。**还缺**：前端面板、真实 `getStats()` 上报（目前 0 引用）、会话结束 summary 日志。

**落地建议**：

- 后端已有 `GET /api/diagnostics`（含 `devices/pipelines/sessions/errors/transitions`）与 `/api/session/stats`；**待办是前端**：`console.js`/`screen.js` 消费 `/api/status`，设备卡显示 `pipeline.state` 与 `last_error`；
- `screen.js` 每 5s 把 `RTCPeerConnection.getStats()` 摘要（RTT、jitter、丢包、FPS、码率）`POST /api/session/stats`；目前后端字段齐全但前端 0 引用；
- 会话结束（`Agent.Stop`/`setCleanup`）打一行 summary，字段与 ws-scrcpy-web 对齐，方便用户复制报障；
- 注意隐私：日志不要打印剪贴板内容/设备名以外的敏感信息。

### 6.4 背压/拥塞丢弃（ws-scrcpy-web 的 StreamCongestion，改造后使用；未落地）

**参考**：`StreamCongestion` 的 4 MiB → 1 MiB 双水位；拥塞时丢视频/音频，恢复时等关键帧；config 包永不丢；文档明确“不要 pause 设备 socket，否则延迟会累积成几秒/几分钟”。

**WebScreen 的差异**：WebRTC 走 UDP，Pion 不会像 `ws` 那样在服务端无限缓冲；但**编码器是固定码率**，弱网时丢包/重传会让画面卡顿、延迟上升。因此不需要照搬“按 bufferedAmount 丢包”，而应做：

- 监测 `PC.GetStats()` 的 `packetsLost`/`jitter`/`nackCount`/`pliCount` 与 `availableIncomingBitrate`（如有）；
- 连续 2 个采样周期丢包 > 5% 或 RTT > 300ms → 主动跳帧（丢 delta，保留关键帧）或提示“网络不佳，建议切流畅档”；
- 真正要降码率只能重开会话（scrcpy 协议限制），所以 UI 要允许“一键降档重连”，并在重连时复用同一个 device session，避免用户重新选设备。

### 6.5 设备操作层：push/install/scan/screencap（scrcpy + QtScrcpy + ws-scrcpy-web；契约已就绪、实现待补）

**参考**：

- scrcpy 拖拽 APK → 安装；拖拽文件 → `adb push` 到 `--push-target`（默认 `/sdcard/Download/`），成功后发 `TYPE_SCAN_FILE` 让媒体库刷新；
- QtScrcpy 拖拽 APK/文件，`pushFilePath` 可配置；分组广播安装/推送；
- ws-scrcpy-web 文件管理器（列表/上传/下载/删除/批量/进度）；
- stf 文件浏览器（列表/下载）+ 拖拽 APK 安装并启动。

**WebScreen 现状**：`doc/api.md` 已定义 `/api/files/*` 与 `/api/device/ops/*`，`webmaster.go` 已注册路由，但实现全部 501。**落地建议**：

1. 服务端 `DeviceOps` 接口：
   ```go
   type DeviceOps interface {
       List(ctx, path) ([]FileInfo, error)
       Pull(ctx, remote, w io.Writer, progress func(int64)) error
       Push(ctx, local io.Reader, remote string, mode os.FileMode, progress func(int64)) error
       Install(ctx, apk io.Reader, progress func(int64)) (string, error)
       Screenshot(ctx) ([]byte, error)
   }
   ```
   - adb 模式：`adb shell ls -la`、`adb pull`、`adb push`、`adb install -r`、`adb exec-out screencap -p`；
   - local-root 模式：`su -c` 执行等价命令（注意参数用 base64/单引号包裹，项目里已经踩过“adb shell 空格重拼”的坑，见 `handleBacklight.go` 的注释）；
2. 推送后调用 scrcpy 控制消息 `SCAN_FILE(22)`（若 server 版本支持），否则 `am broadcast -a android.intent.action.MEDIA_SCANNER_SCAN_FILE`；
3. 前端：文件管理器复用 ws-scrcpy-web 的交互（面包屑、多选、拖拽上传、进度、删除确认），但**不要**复用其 GPL 代码；
4. 安全：限制可浏览目录（默认 `/sdcard/`），禁止 `..` 穿越；安装 APK 需要显式确认；所有操作记审计日志（谁、哪台设备、什么文件）。

### 6.6 事件驱动设备监控（stf / gnirehtet）

**参考**：stf `lib/units/provider/index.ts` 用 adbkit `trackDevices()`；gnirehtet `relay-rust/src/adb_monitor.rs` 直接连 127.0.0.1:5037，发 `host:track-devices`，按 4 字节十六进制长度解析帧。

**落地建议**：

- 保留现有 2s 轮询作为兜底（简单、够用）；
- 增加 `track-devices` 长连接：设备插入/拔出/授权状态变化立即触发 `poll()`，UI 通过 `/api/adb/events` 或 SSE/WebSocket 推送；
- 注意 adb server 重启/被杀：长连接断开后指数退避重连，并回退到轮询；
- 事件里去重（同一 serial 的 ONLINE 重复事件不要刷屏）。

### 6.7 分组广播（QtScrcpy）

**参考**：`GroupController` 遍历 `m_devices`，对每个动作调用同名方法；`isHost` 跳过本机；`startApp`/`pushFile`/`installApk`/`screenshot`/`clipboard` 都是这样。

**落地建议**：

- 设备台支持多选 → “批量操作”菜单；
- 服务端 `POST /api/devices/batch`，body 为 `{serials:[], action:"install|push|screenshot|screen_off|reboot", payload:{}}`；
- 逐台执行、逐台返回 `{serial, ok, error}`；并发度可配置（默认 2～4，避免 USB 带宽/CPU 打满）；
- 失败不中断其余设备；前端显示汇总。

### 6.8 虚拟显示的“完整参数面板”（scrcpy / QtScrcpy）

**参考**：QtScrcpy `dialog.cpp` 的 `initAdvancedDisplayUi()`：display mode（主屏/已有 ID/新建）、display id、virtual size/DPI、crop、flex、IME policy、system decorations、destroy content、start app、keep active。

**落地建议**：

- 修正 `new_display` 参数：`fmt.Sprintf("%s/%d", resolution, dpi)`，DPI 由用户填（默认 160/240），不再用 `max_fps`；
- 补 `display_id`（`--display-id`）、`start_app`（`TYPE_START_APP` 或 server 参数 `start_app`）、`flex_display`、`display_ime_policy`、`no_vd_system_decorations`、`no_vd_destroy_content`；
- 运行期 resize：`TYPE_RESIZE_DISPLAY(21)` + 前端把 `<video>` 尺寸变化节流后发送；注意 session packet 的 `client resized` 标志会带来新的会话尺寸，前端要更新触摸坐标映射（ws-scrcpy-web 25.x 的 canvas/coded size 对齐问题就是同类坑）；
- 产品化：把“虚拟显示”包装成“应用副屏/多开”，默认 `start_app` 为空时提示“没有 launcher 的虚拟显示会是黑屏”。

### 6.9 其它可借的小机制

- **scrcpy 的 `--push-target` + 媒体扫描**：推送后立刻在相册可见；
- **stf 的 standalone 弹窗 + 窗口几何记忆**：多设备巡检时每台一个窗口，位置记忆；
- **ws-scrcpy-web 的流摘要 + 锁屏提示**：把“为什么黑屏”直接告诉用户；
- **gnirehtet 的 `PersistentRelayTunnel`**：会话层“失败即重建”，比“整个进程退出”健壮；
- **QtScrcpy 的键位映射 JSON**：如果未来做“键盘映射/游戏模式”，这是现成的格式参考（注意其脚本与示例的许可证）。

---

## 7. 哪些不要照搬（及理由）

| 不要照搬 | 理由 |
|---|---|
| **ws-scrcpy-web 的 WebSocket 多路复用 + WebCodecs 解码管线** | TCP 队头阻塞、浏览器兼容性（WebCodecs 在部分浏览器/版本不可用）、实现复杂度高；WebScreen 的 WebRTC/UDP + 原生 `<video>` 在实时性上更优。只借它的看门狗/诊断/拥塞策略，不要换传输层。 |
| **stf 的 RethinkDB + ZeroMQ + protobuf + 每设备进程** | 为几百台设备/多租户/分布式设计；NAS 单二进制引入这些会显著增加安装体积、运维复杂度和故障面。只借“owner/reservation/包级鉴权”的语义。 |
| **QtScrcpy 的 Qt/OpenGL 桌面 UI 与 qmake 构建** | 与 Web 前端不匹配；其核心价值在“分组广播 + 参数面板”的设计，不在代码。 |
| **minicap/minitouch（stf）** | JPEG 流 + 独立二进制，延迟高、无音频、需要按 ABI/SDK 推送；与 WebRTC 管线冲突。 |
| **scrcpy 的 C 客户端/SDL 窗口/FFmpeg 录制代码** | WebScreen 是 Go + 浏览器，嵌入 FFmpeg 会带来体积、构建、LGPL/GPL 合规负担；录屏优先浏览器 `MediaRecorder` 或轻量 Go muxer。 |
| **gnirehtet 的 VpnService/网络转发** | 与投屏无关；IPv6 不支持、项目停维护；只借 `track-devices` 与“隧道重建”模式。 |
| **ws-scrcpy-web 的 GPL-3.0 代码直接拷贝** | 见 §8；可以“照思路重写”，不要“复制粘贴”。 |
| **stf 的 minicap JPEG 质量“启动时固定”** | WebScreen 已经有 H.264/H.265，没必要退回 JPEG；画质调节应走编码参数/分辨率。 |
| **QtScrcpy 的 sndcpy 音频** | Android 10+、README 自己都不推荐；WebScreen 的 scrcpy 音频（Android 11+）更现代。 |

---

## 8. 许可证合规提示（重点：AGPL-3.0）

### 8.1 WebScreen 自身的义务

WebScreen 根 `LICENSE` 是 **GNU AGPL v3** 全文，README 标注 “AGPL-3.0”。AGPL-3.0 的关键义务：

1. **网络交互（§13）**：如果你**修改**了 WebScreen 并通过网络让用户交互，修改版必须向这些远程用户显著提供 **Corresponding Source**（对应源码）。未修改的自托管部署，源码义务主要来自“分发”（§6）：把二进制/安装包给别人时，要提供对应源码。仓库公开 + 发布页给源码链接通常即可覆盖这两种情况。
2. **修改版仍需 AGPL**：分发修改版必须以 AGPL 授权，并保留版权/许可声明、标明修改。
3. **不得附加额外限制**：不能加“禁止商用/禁止再分发”等限制。
4. **专利条款**：AGPLv3 含专利许可（§11）；合并 Apache-2.0 代码时两套专利条款并存，保留其声明即可，但不要据此认为“专利风险为零”。
5. **建议明确 “only” 还是 “or later”**：README 只写 “AGPL-3.0” 有歧义；建议在 README/源码头写 `AGPL-3.0-only`（或 `-or-later`）的 SPDX 标识，避免下游理解不一致。

### 8.2 各项目许可证兼容性

| 项目 | 许可证 | 与 AGPL-3.0 的兼容性 | 复用时的义务 |
|---|---|---|---|
| scrcpy | Apache-2.0 | **兼容**（ASF 官方：Apache-2.0 与 GPLv3 兼容；AGPLv3 与 GPLv3 同源，业界普遍认为可并入 AGPLv3 作品；严格结论建议法务确认） | 保留版权与许可声明、附 Apache-2.0 文本；如修改需说明；如上游有 NOTICE 需保留（scrcpy 仓库当前无 NOTICE） |
| ws-scrcpy-web | **GPL-3.0-only** | **可通过 AGPLv3 §13 组合**：允许把 AGPL 作品与 GPLv3 作品链接/合并为一个作品；AGPL 部分继续适用 AGPL，GPL 部分继续适用 GPLv3 | 保留 GPLv3 声明与版权、提供完整对应源码、标明修改；不能把 GPL 部分“改授权”为 AGPL；分发组合作品时同时满足两套许可 |
| QtScrcpy | Apache-2.0（源码） | 兼容 | 保留声明；**其运行时链接的 FFmpeg/Qt 是另一层许可**：FFmpeg 可能是 LGPL-2.1+ 或 GPL（取决于构建选项），Qt 开源版为 LGPLv3；不要直接复制其二进制/动态库 |
| stf | Apache-2.0（LICENSE 正文） | 兼容 | 保留 CyberAgent/OpenSTF/Orange SA 版权与 Apache 文本；其依赖 minicap/minitouch 需各自核对许可证 |
| gnirehtet | Apache-2.0 | 兼容 | 保留版权与许可文本 |
| NetrisTV/ws-scrcpy（上游） | MIT | 兼容 | 保留版权与许可声明 |
| WebScreen 内嵌 scrcpy-server v5.0.1 | Apache-2.0 | 兼容 | 保留 `sdriver/scrcpy/bin/LICENSE`；发布 fpk/APK 时把该 LICENSE 一并带出；提供上游 v5.0.1 源码链接；如修改过 jar，需按 Apache-2.0 说明修改，并按 AGPL 提供对应源码 |

### 8.3 具体行动清单

1. **新增 `THIRD-PARTY-NOTICES.md`**，逐项列出：scrcpy-server（Apache-2.0，v5.0.1，含 LICENSE 路径）、Go 依赖（Pion MIT、Gin MIT 等）、前端若引用的第三方库；ws-scrcpy-web 只写“思路参考”不写“代码来源”，除非真的复制了代码。
2. **fpk/APK 打包时携带许可证**：`/app/.../LICENSE`、`scrcpy-server` 的 Apache 文本；在“关于”页面放“开源许可”入口。
3. **源码可获取**：README/关于页给出仓库地址与版本 tag；如果分发修改版，提供对应 tag 的源码包或链接。
4. **如果复制 ws-scrcpy-web 的代码**：
   - 在文件头保留其 GPLv3 版权与许可声明；
   - 在 `THIRD-PARTY-NOTICES.md` 写明来源 commit/文件；
   - 因为 WebScreen 是 AGPL，组合依赖 AGPLv3 §13；建议法务复核；
   - 更稳妥的做法：**只借鉴机制，按 WebScreen 的 Go/JS 架构重写**（本报告建议的默认路径）。
5. **不要复制 QtScrcpy 的二进制/FFmpeg 动态库**；如需录制，用浏览器 API 或自建 muxer，避免把 LGPL/GPL 依赖带进 fpk/APK。
6. **清理未使用的 scrcpy-server v4.0/v4.1**：减少体积，也减少“到底哪个 jar 在跑”的混淆；若保留，同样附 LICENSE。
7. **商标/命名**：README 已注明“基于 scrcpy”，属于合理指示性使用；不要暗示 Genymobile 官方背书，也不要把 “scrcpy” 作为产品名主体。

### 8.4 一个容易忽略的点：AGPL 的“网络服务”边界

如果 WebScreen 只是“装在用户 NAS 上的自托管软件”，用户就是软件使用者，仓库公开 + 安装包附源码链接通常足够；如果未来提供 **托管服务**（厂商统一部署、用户通过网页使用），且厂商**修改过** WebScreen，则必须对每个远程用户提供修改版的对应源码，这是 AGPL 与 GPL 最大的区别。产品化/商业化前需要明确这一层。

---

## 9. 未能确认的内容（明确列出，避免当成事实）

| # | 事项 | 现状 | 说明 |
|---|---|---|---|
| 1 | ws-scrcpy-web 同一页面是否支持同时多路串流 | 未确认 | README 描述的是“弹窗式单路 + 关闭回到设备列表”；`startStream()` API 可在任意容器起流，但 UI 是否允许同页多路没有明确证据 |
| 2 | ws-scrcpy-web 是否允许多个客户端同时控制同一设备 | 未确认 | 代码按 WebSocket 连接创建 `ScrcpyConnection`，没有全局所有权表；但 25.11 描述了“前一个会话占住设备”的现象，二者关系未在文档中说明 |
| 3 | ws-scrcpy-web 25.11 中“4 分钟才释放”的浏览器侧根因 | 未确认 | 文档明确写“which browser behavior produced the 4-minute case is not established” |
| 4 | QtScrcpy 是否支持 UHID | 倾向于否 | `QtScrcpyCore` 的 `ControlMsg` 只有 scroll/clipboard/display power/rotate 等，未见 UHID；但核心库是子模块，未逐文件核对 |
| 5 | QtScrcpy 是否自动感知 USB 热插拔 | 未确认 | README 只描述“刷新设备列表”；源码中未见 `track-devices` |
| 6 | QtScrcpy 的自动编码器回退 | 未确认 | 有编码器预设，但未见“失败自动换编码器”的逻辑 |
| 7 | QtScrcpy 是否有统计/诊断面板 | 未确认 | 核心库有 `fpscounter`，UI 是否展示未核对 |
| 8 | stf 是否有录屏功能 | 倾向于否 | 仓库中未发现 `screenrecord`/录像相关实现；只有截图面板 |
| 9 | stf 是否支持文件上传 | 倾向于否 | `wire.proto` 只有 `FileSystemList/Get`；Explorer 代码只有下载 |
| 10 | scrcpy 是否有内建截图命令 | 倾向于否 | `doc/`、README、选项列表中未见截图；只有录制 |
| 11 | WebScreen 的虚拟显示是否在真机验证过 | 未确认 | 代码路径存在，但 `new_display` 的 DPI 参数明显错误，未见测试/文档说明其可用性 |
| 12 | WebScreen 的 `TYPE_SET_DISPLAY_POWER(10)` 是否可用 | 未确认 | 常量存在，`SendEvent` 无分支；黑屏走 sysfs，未验证 display power 路径 |
| 13 | WebScreen LICENSE 是 “AGPL-3.0-only” 还是 “or later” | 未确认 | LICENSE 是 AGPLv3 全文，README 写 “AGPL-3.0”，没有 SPDX 后缀 |
| 14 | QtScrcpy 仓库内 FFmpeg 的具体构建许可 | 未确认 | 仓库不含第三方二进制；发行包中的 FFmpeg 需按其构建选项判断 LGPL/GPL |
| 15 | stf 依赖的 minicap/minitouch 许可证 | 未确认 | 未逐个抓取；使用前需核对各自仓库 |
| 16 | WebScreen 是否启用 Pion 的发送端带宽估计（TWCC/GCC） | 未确认 | 只看到 `webrtc.RegisterDefaultInterceptors`；默认拦截器是否包含 `cc`/发送端 BWE 未逐版本核对，因此“画质随带宽自动调整”不能作为既有能力对外宣称 |
| 17 | WebScreen 的 `0x63` 关键帧请求在真实弱网下是否足够 | 未确认（代码事实是“只在 2s 后比例不匹配时发一次”） | 该路径能调到 `PLIRequest()`，但没有周期触发；实际恢复效果未做弱网测试 |
| 18 | ws-scrcpy-web 是否支持 APK 安装 | 倾向于否 | README/源码中未发现安装入口；文件管理器只有上传/下载/删除 |
| 19 | ws-scrcpy-web 是否支持截图/录屏 | 倾向于否 | README/源码中未发现 `MediaRecorder` 或截图入口；统计浮层只显示指标 |
| 20 | 前端是否已经消费 `/api/status`/`/api/diagnostics`/`/api/session/stats` | 报告快照时为否（`public/` 引用数 0） | 并行工作流可能在报告之后接入；交付前需再 grep 一次，若已接入则 §2.3/§5 相应条目应删除 |
| 21 | `supervisor` 的 6s STALLED 阈值在弱网/锁屏/静态画面下是否误判 | 未确认 | 代码有 `subscribers==0` 与首帧宽限，但没有真机长稳测试数据；锁屏黑屏会被误判为 STALLED 吗？需实测 |

---

## 10. 参考资料（均为本次抓取，2026-11-03）

### scrcpy

- 仓库：https://github.com/Genymobile/scrcpy
- README（v5.0.1）：https://github.com/Genymobile/scrcpy/blob/master/README.md
- 视频：https://github.com/Genymobile/scrcpy/blob/master/doc/video.md
- 音频：https://github.com/Genymobile/scrcpy/blob/master/doc/audio.md
- 控制/只读/剪贴板/文件拖拽：https://github.com/Genymobile/scrcpy/blob/master/doc/control.md
- 虚拟显示：https://github.com/Genymobile/scrcpy/blob/master/doc/virtual-display.md
- OTG：https://github.com/Genymobile/scrcpy/blob/master/doc/otg.md
- 设备（turn-screen-off/stay-awake/start-app）：https://github.com/Genymobile/scrcpy/blob/master/doc/device.md
- 录制：https://github.com/Genymobile/scrcpy/blob/master/doc/recording.md
- 开发者/协议：https://github.com/Genymobile/scrcpy/blob/master/doc/develop.md
- 键盘（UHID/AOA）：https://github.com/Genymobile/scrcpy/blob/master/doc/keyboard.md
- 鼠标：https://github.com/Genymobile/scrcpy/blob/master/doc/mouse.md
- 控制消息定义：https://github.com/Genymobile/scrcpy/blob/master/server/src/main/java/com/genymobile/scrcpy/control/ControlMessage.java
- 客户端控制消息头：https://github.com/Genymobile/scrcpy/blob/master/app/src/control_msg.h
- 许可证：https://github.com/Genymobile/scrcpy/blob/master/LICENSE

### ws-scrcpy-web

- 仓库：https://github.com/bilbospocketses/ws-scrcpy-web
- README（功能/文件管理器/嵌入/服务模式）：https://github.com/bilbospocketses/ws-scrcpy-web/blob/main/README.md
- 技术指南（§25 黑屏/看门狗/拥塞）：https://github.com/bilbospocketses/ws-scrcpy-web/blob/main/docs/TECHNICAL_GUIDE.md
- 第三方声明（MIT 上游 + Apache scrcpy-server）：https://github.com/bilbospocketses/ws-scrcpy-web/blob/main/THIRD-PARTY-NOTICES.md
- `package.json`（GPL-3.0-only、Node ≥24）：https://github.com/bilbospocketses/ws-scrcpy-web/blob/main/package.json
- `ScrcpyOptions.ts`（displayId）：https://github.com/bilbospocketses/ws-scrcpy-web/blob/main/src/server/ScrcpyOptions.ts
- 上游 ws-scrcpy（MIT）：https://github.com/NetrisTV/ws-scrcpy

### QtScrcpy

- 仓库：https://github.com/barry-ran/QtScrcpy
- 中文 README（功能/快捷键/分组/录制）：https://github.com/barry-ran/QtScrcpy/blob/dev/README_zh.md
- 高级显示设置：https://github.com/barry-ran/QtScrcpy/blob/dev/QtScrcpy/ui/dialog.cpp
- 分组控制：https://github.com/barry-ran/QtScrcpy/blob/dev/QtScrcpy/groupcontroller/groupcontroller.cpp
- 核心库（子模块）：https://github.com/barry-ran/QtScrcpyCore
- 许可证：https://github.com/barry-ran/QtScrcpy/blob/dev/LICENSE

### stf

- 仓库：https://github.com/DeviceFarmer/stf
- README（功能总览）：https://github.com/DeviceFarmer/stf/blob/master/README.md
- 设备表/owner 索引：https://github.com/DeviceFarmer/stf/blob/master/lib/db/tables.ts
- 设备 worker/插件树：https://github.com/DeviceFarmer/stf/blob/master/lib/units/device/index.ts
- 包级权限/会话校验：https://github.com/DeviceFarmer/stf/blob/master/lib/units/websocket/device-access.ts
- 只读/控制页：https://github.com/DeviceFarmer/stf/blob/master/res/app/src/features/control/ControlPage.tsx
- invite/kick/release：https://github.com/DeviceFarmer/stf/blob/master/res/app/src/core/group.ts
- REST API（reserve/release）：https://github.com/DeviceFarmer/stf/blob/master/doc/API.md
- 屏幕流/JPEG 质量：https://github.com/DeviceFarmer/stf/blob/master/lib/units/device/plugins/screen/stream.ts
- 安装 APK：https://github.com/DeviceFarmer/stf/blob/master/lib/units/device/plugins/install.ts
- `stf doctor`：https://github.com/DeviceFarmer/stf/blob/master/lib/cli/doctor/index.ts
- 许可证：https://github.com/DeviceFarmer/stf/blob/master/LICENSE

### gnirehtet

- 仓库：https://github.com/Genymobile/gnirehtet
- README（原理/adb reverse/不维护声明）：https://github.com/Genymobile/gnirehtet/blob/master/README.md
- `RelayTunnel.java`（localabstract + client id）：https://github.com/Genymobile/gnirehtet/blob/master/app/src/main/java/com/genymobile/gnirehtet/RelayTunnel.java
- `PersistentRelayTunnel.java`（自动重建）：https://github.com/Genymobile/gnirehtet/blob/master/app/src/main/java/com/genymobile/gnirehtet/PersistentRelayTunnel.java
- `adb_monitor.rs`（track-devices）：https://github.com/Genymobile/gnirehtet/blob/master/relay-rust/src/adb_monitor.rs

### WebScreen 本地文档与代码

- API 契约（v1.4.0，含 `/api/status`、`/api/diagnostics`、`/api/files/*`、`/api/device/ops/*`）：`doc/api.md`
- 自动恢复：`webservice/supervisor.go`、`webservice/session.go`
- 健康/状态：`webservice/health.go`、`webservice/apiSystem.go`
- 文件/设备操作占位：`webservice/apiFiles.go`、`webservice/apiDeviceOps.go`

### 许可证

- AGPL-3.0 全文（§13 网络交互与 GPLv3 组合）：https://www.gnu.org/licenses/agpl-3.0.html
- Apache-2.0：https://www.apache.org/licenses/LICENSE-2.0
- Apache 官方“Apache-2.0 与 GPLv3 兼容”说明：https://www.apache.org/licenses/GPL-compatibility.html

---

## 附录 A：scrcpy 协议速查（WebScreen 已实现/未实现）

### A.1 视频帧头（12 字节）

| 位 | 含义 |
|---|---|
| byte0 bit7 | media packet 标志 |
| byte0 bit6 | config packet（SPS/PPS 等） |
| byte0 bit5 | key frame |
| byte0 bit0–4 + byte1–7 | PTS（61 位，微秒） |
| byte8–11 | packet size（大端） |

session packet 与 media packet 用首字节最高位区分；session packet 含宽高与 `client resized` 标志。

### A.2 控制消息（client → device，WebScreen 的 `sdriver/scrcpy/messages.go`）

| 编号 | 名称 | WebScreen |
|---|---|---|
| 0 | INJECT_KEYCODE | 已实现 |
| 1 | INJECT_TEXT | 未实现（可用 UHID 键盘替代） |
| 2 | INJECT_TOUCH_EVENT | 已实现 |
| 3 | INJECT_SCROLL_EVENT | 已实现 |
| 4 | BACK_OR_SCREEN_ON | 未实现（有 UHID/按键脚本） |
| 5–7 | 通知/设置/收起面板 | 未实现 |
| 8 | GET_CLIPBOARD | 已实现（前端按钮被注释掉） |
| 9 | SET_CLIPBOARD | 已实现 |
| 10 | SET_DISPLAY_POWER | **未实现**（常量在，无发送函数） |
| 11 | ROTATE_DEVICE | 已实现 |
| 12–14 | UHID_CREATE/INPUT/DESTROY | 已实现 |
| 15 | OPEN_HARD_KEYBOARD_SETTINGS | 未实现 |
| 16 | START_APP | **未实现**（虚拟显示缺 start app） |
| 17 | RESET_VIDEO | 已实现（`TYPE_REQUEST_IDR` 别名） |
| 18–20 | CAMERA_* | 未实现 |
| 21 | RESIZE_DISPLAY | **未实现**（flex/resize 缺） |
| 22 | SCAN_FILE | **未实现**（文件推送后刷新媒体库缺） |

### A.3 设备消息（device → client）

| 编号 | 名称 | WebScreen |
|---|---|---|
| 0 | CLIPBOARD | 已实现（0x17 转发到浏览器） |
| 1 | ACK_CLIPBOARD | 未实现（`transferControlMsg` 的 `default` 分支直接丢弃） |
| 2 | UHID_OUTPUT | 未实现（只有常量；手柄 rumble/键盘 LED 等反馈不会回传） |

---

## 附录 B：建议的落地顺序（供规划参考）

> 工期为撰写者按“熟悉代码库的 1 名工程师”做的粗略估算，不是团队承诺；实际取决于测试设备与兼容性验证。

| 阶段 | 内容 | 预估 | 验收标准 |
|---|---|---|---|
| P0-1 | 诊断前端面板（后端 API 已完成；补流摘要 + getStats 上报） | 1–2 天 | 页面可看到帧数/字节/首帧/RTT/丢包/IDR/最后错误；会话结束有摘要 |
| P0-2 | 浏览器侧恢复（服务端 supervisor 已完成；补 ICE restart/信令重连） | 2–3 天 | 拔插 USB/切网/锁屏解锁后自动恢复；不刷新页面也能回到画面；UI 有 RECONNECTING |
| P0-3 | 控制权租约（单控制者/只读/交接） | 3–5 天 | 第二人打开为只读；申请/交接/踢出可用；服务端拒绝非 owner 输入 |
| P0-4 | 文件/APK/截图实现（路由/契约已就绪，当前 501） | 3–5 天 | 可浏览/上传/下载/删除；APK 安装有结果；截图可保存；local-root 模式同样可用 |
| P1-1 | 虚拟显示修正与完整参数 | 3–4 天 | DPI 正确；可指定 display id/新建/start app/flex/resize |
| P1-2 | 分组批量操作 | 2–3 天 | 多选设备批量安装/推送/截图/黑屏，逐台结果可见 |
| P1-3 | 编码失败回退 + 画质三档 | 2–3 天 | 失败自动降档；UI 可切流畅/均衡/高清 |
| P1-4 | track-devices 事件化 | 1–2 天 | 插拔亚秒级出现；adb server 重启后自动恢复 |
| P2 | 录屏、摄像头、多租户等 | 按需 | — |

---

*本报告基于公开资料与本地代码阅读；标注“未确认”的条目请勿在对外文档中当作既定事实。*
