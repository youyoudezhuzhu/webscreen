# WebScreen Go 后端审计（01）：`webservice/` 与 `utils/`

> 审计对象：WebScreen 仓库中除 `sdriver/`、`streamAgent/` 之外的 `webservice/**/*.go`、`utils/*.go`。
> 审计方式：逐文件、逐函数只读精读；交叉核对 Pion `webrtc/v4`、`ice/v4`、Gin 依赖源码以确认回调/默认值语义；`go vet` 静态检查。
> **审计基线：`git HEAD` = `fd319d3`（"fix(1.2.15): 修复上一提交中版本文件被清空的问题"）。**
> 本报告所有行号均指 `git show HEAD:<path>` 的行号，可用 `git show HEAD:webservice/xxx.go | nl -ba` 复核。
> 审计期间工作区出现了并发未提交改动（`health.go`、`session.go`、`supervisor.go`、`apiSystem.go` 等新增，`main.go`、`webmaster.go`、`handleScreen.go`、`handleUnlock.go`、`jwt.go`、`webRTCManager.go`、`streamAgent/*` 等被修改），**这些 WIP 改动不属于本报告结论的基线**；它们对本文结论的影响单独列在附录 B。
> 本文只做审计，不修改任何代码。

---

## 0. 结论摘要

- 整体是一个"能跑通主流程"的早期实现：浏览器 SDP/WS 信令 → 共享 Track → scrcpy/linux Agent → DataChannel 控制这条主链路清晰；但**生命周期、失败路径、认证与可观测性是明显短板**。
- 最严重的两类问题：
  1. **认证/权限边界在默认配置下几乎不存在**（PIN 默认空、WebSocket `CheckOrigin` 全放行），同网段任意网页可接管已连接的手机；
  2. **会话失败/退出路径大量依赖"ICE 自己坏掉"来清理**，叠加 `MAX_CLIENTS_PER_DEVICE` 的取模覆盖逻辑，会出现"第 5 个观众把第 1 个观众挤掉、随后把自己也删掉"的连锁失效。
- `go vet ./webservice/... ./utils/...` 在审计时无输出；但 `go vet` 覆盖不到本文绝大多数并发/生命周期问题。仓库当前 **0 个 `*_test.go`**。

| 级别 | 数量（本报告） | 典型问题 |
|---|---|---|
| P0 | 2 | 解锁记录未加锁导致并发 map fatal；默认无 PIN + 全放行 Origin 导致设备被任意网页接管 |
| P1 | 12 | 第 5 个观众覆盖/误删；失败路径 PeerConnection 泄漏；Start 失败无清理；刷新后 agent 空转；孤儿 Agent；Agent 死亡无检测；JWT 密钥可预测；PIN 爆破；ADB 锁内无超时阻塞；Wi-Fi 自动重连缺失；混合编解码互相冻结 |
| P2 | 15 | 设备列表错误处理、数据竞争、STUN/端口硬编码、无写超时、设备标识可伪造、Rescan 打断串流、持久化非原子、关闭无优雅退出等 |
| P3 | 18+ | 死代码、重复代码、日志噪声、leftTries 差一、常量未用、无测试等 |

---

## 1. 审计元信息与方法

| 项 | 内容 |
|---|---|
| 基线提交 | `fd319d3`（2026-10-09） |
| 审计范围文件 | `webservice/webRTCManager.go`、`webSocketManager.go`、`webmaster.go`、`apiADB.go`、`apiDevices.go`、`device.go`、`deviceDiscovery.go`、`handleScreen.go`、`handleBacklight.go`、`handleUnlock.go`、`jwt.go`、`webservice/android/*.go`、`webservice/linux/*.go`、`utils/*.go` |
| 排除 | `sdriver/**`、`streamAgent/**`（仅在与本层生命周期强相关时引用其接口语义，不计入本层问题清单） |
| 静态检查 | `GOFLAGS=-mod=mod go vet ./webservice/... ./utils/...` 无输出（审计时） |
| 依赖核对 | `pion/webrtc/v4@v4.2.22`：`onConnectionStateChange` 用 `go handler(cs)` 异步执行；`pion/ice/v4@v4.4.5`：disconnected 5s、failed 25s；`gin@v1.12.0`：默认 `trustedProxies = 0.0.0.0/0, ::/0`、`ForwardedByClientIP = true` |
| 测试 | 全仓库 `*_test.go` 数量为 0 |

---

## 2. 当前架构说明

### 2.1 进程与启动

```
main.go
 ├─ flag: -host 0.0.0.0 -port 8081 -pin "" -local-root=false
 ├─ PIN 校验（仅 6 位数字；空字符串合法）
 ├─ utils.SetLocalRootMode(localRoot)
 ├─ webMaster := webservice.Default(publicFS)
 ├─ webMaster.SetPIN(pin)
 ├─ go webMaster.Serve(host, port)
 │    ├─ if !localRoot { android.GetManager().Start() }   // 2s 轮询 adb
 │    ├─ setRouter() -> gin.Default()
 │    └─ router.Run(host+":"+port)                        // http.ListenAndServe，无超时
 └─ <-SIGINT -> webMaster.Close()                          // Close() 为空实现
```

关键事实：

- 只监听 `os.Interrupt`（`main.go:47`），**不监听 SIGTERM**；fnOS/systemd/容器停止通常发 SIGTERM，`Close()` 不会执行。
- `WebMaster.Close()` 是空函数（`webmaster.go:150-155`），HTTP server、Agent、PeerConnection、ADB 轮询都没有被显式关闭。
- `Serve` 内 `log.Fatalf`（`webmaster.go:145-147`）在端口占用时直接 `os.Exit`，绕过 `main` 的 defer。
- 使用 `gin.Default()`（Logger+Recovery）：HTTP handler 的 panic 可被恢复，但 **Pion/Agent 回调 goroutine 里的 panic 不在 Recovery 范围**，会直接杀进程。

### 2.2 路由与认证边界

`webmaster.go:59-125`：

| 路由 | 方法 | 是否受 PIN 中间件保护 | 说明 |
|---|---|---|---|
| `/static/*` | GET | 否（注册在 `r.Use` 之前） | 内嵌前端资源 |
| `/unlock` | GET | 否 | 解锁页 |
| `/api/unlock` | POST | 否 | PIN 换 JWT |
| `/` | GET | 否 | 302 → `/console` |
| `/screen/:id` | GET | 是（若 PIN 非空） | 静态 `screen.html` |
| `/screen/ws` | GET(Upgrade) | 是（若 PIN 非空） | 信令 + WebRTC 握手 |
| `/console` | GET | 是 | 控制台页 |
| `/api/device/list` 等 | GET/POST | 是 | 设备/会话 API |
| `/api/adb/*` | GET/POST | 是 | 统一 ADB 管理 |
| `/api/screen/backlight` | POST | 是 | 受控端黑屏 |

认证链：

```
POST /api/unlock {pin}
  -> handleUnlock: 若 req.PIN == wm.pin
  -> GenerateToken(): HS256, role=admin, exp=2h, secret=[]byte(time.Now().String())
  -> Set-Cookie: auth_token=...; Path=/; MaxAge=7200; HttpOnly; Secure=false
  -> 后续 HybridAuthMiddleware 从 Cookie 或 Authorization: Bearer 取 token
  -> jwt.ParseWithClaims(... HMAC ...)
```

注意：`r.Use(PIN middleware)` 发生在 `/unlock`、`/api/unlock`、`/`、`/static` 注册之后。Gin 在注册路由时就把当时的 `Handlers` 复制进路由树，因此这些先注册的路由**永远不会**被后面的 `Use` 追上——这是有意为之，也是为什么默认无 PIN 时所有 API 完全裸露（见 P0-02）。

### 2.3 数据流：从浏览器到设备

```
[Console]
GET /api/device/list ──> WebMaster.handleListDevices
        └─ android.GetDevices()
             ├─ local-root: 返回本机虚拟设备
             ├─ android.Manager.legacyDevices()（已启动时）
             └─ 否则直接解析 `adb devices -l`（回退路径）
        └─ linux.GetDevices()（默认被 utils.HideLocalDesktop() 隐藏）
POST /api/device/connect|pair ──> adb connect / adb pair
GET/POST /api/adb/* ──> android.Manager（USB/Wi-Fi 注册表、事件、重命名、断开、重连、rescan）

[Screen]
GET /screen/:id ──> screen.html
JS: RTCPeerConnection.createOffer()
    -> 等待 ICE gathering complete
    -> new WebSocket("/screen/ws")
    -> send AgentConfig{device_type, device_id, ip, port, sdp, av_sync, driver_config...}

Server: handleScreenWS
  ├─ 读 AgentConfig（无大小/字段校验）
  ├─ 若请求 h265 而浏览器 SDP 不含 H.265/HEVC：把 driver_config.video_codec 改成 h264
  ├─ deviceIdentifier = type + "_" + id + "_" + ip + "_" + port
  ├─ WebRTCManager.NewSubscriber(deviceIdentifier, sdp, config)
  │    ├─ 按 codec 建 MediaEngine（H264/H265/AV1 + Opus）
  │    ├─ NewPeerConnection（STUN=stun.l.google.com，UDP 51200-51299）
  │    ├─ 取/建 DeviceBroadcaster（共享 VideoTrack/AudioTrack，按 deviceIdentifier + codecKey 缓存）
  │    ├─ AddTrack(shared tracks) -> SetRemoteDescription(offer) -> CreateAnswer -> SetLocalDescription
  │    ├─ 等 ICE gathering complete
  │    └─ receiptNo = currentReceiptNumber[device]  (mod 4)；写入 broadcaster.Subscribers[receiptNo]
  ├─ 回写 {status:ok, sdp:answer, stage:webrtc_init}
  ├─ 轮询直到 PC Connected（1s 间隔，无总超时）
  ├─ WebRTCManager.Start -> ensureAgent
  │    ├─ 若旧 Agent 死亡/配置变化：Close 旧 Agent
  │    ├─ 新 sagent.Agent(config, shared tracks)
  │    ├─ WaitAndGetFinalCodecParams(pc)：轮询 sender.GetParameters().Codecs[0]（最长 10s）
  │    ├─ InitDriver(finalCodec) -> scrcpy/linux driver
  │    ├─ go Agent.Start() -> driver.Start(); ServeVideoStream/ServeAudioStream
  │    └─ go FeedbackEvents -> 遍历 Subscribers -> dataChannelUnordered.Send
  ├─ setCleanup(pc)：仅 Failed/Closed 时删 Subscriber、必要时关 Agent、删 Broadcaster
  ├─ setDataChannelCallback(agent.HandleEvent)
  └─ 保持 WS：20s ping / 50s pong、读二进制 0x63 触发 PLI；WS 关闭时仅 return

[Media/Control]
scrcpy/linux driver -> AVBox channels -> Agent packetize(H264/H265) -> shared TrackLocalStaticRTP
  -> 每个 Subscriber 的 RTPSender -> SRTP -> 浏览器 <video>
浏览器 DataChannel("control-ordered"/"control-unordered") -> Agent.HandleEvent -> driver.SendEvent
驱动 FeedbackEvents（剪贴板/文本 toast） -> DataChannel -> 浏览器
```

`Agent` 与 `Track` 的关系：**一个设备 + 一种 codec 只有一个 `DeviceBroadcaster`，所有观众共享同一对 `TrackLocalStaticRTP`**；Agent 写入共享 Track，Pion 再按订阅者复制 RTP。这是本设计最重要的架构约束，也是"编解码切换会冻住已连接观众"的根因（P1-11）。

### 2.4 并发模型与 goroutine 清单

| 来源 | goroutine | 生命周期终点 | 备注 |
|---|---|---|---|
| Gin | 每个 HTTP 请求一个 | handler 返回 | `handleScreenWS` 会长期占用 |
| `handleScreenWS` | 每个 WS 一个 | WS 读循环退出 | 退出时**不关闭 PC/不删 Subscriber** |
| `handleScreenWS:157-170` | 每个 WS 一个 ping ticker | `pingDone` 关闭 | 正常 |
| `WebRTCManager.Start:284-285` | 每个 Subscriber 两个 RTCP reader | `rtpSender.Read` 出错 | PC 关闭时结束 |
| `ensureAgent:355` | 每个 Agent 一个 `Agent.Start()` | Agent/driver 停止 | |
| `ensureAgent:358-369` | 每个 Agent 一个 Feedback 事件循环 | `FeedbackEvents` 返回 | HEAD 下底层 `controlCh` 不关闭 → 见 §5.3 |
| `streamAgent` | 每 Agent 的 video/audio 流循环 | driver channel 关闭/停止 | 不在本层范围，但影响 Agent.Close 效果 |
| `android.Manager.Start:189` | 一个轮询 goroutine | `stopCh` 关闭（`Stop()` 从未被调用） | 进程内永久 |
| `webSocketManager` | 每个 Agent 一个 Feedback 循环 | 无人调用/永远不结束 | 整个文件是死代码 |
| Pion | 每个 PC 的 ICE/DTLS/SCTP/RTCP 等 | `pc.Close()` | 早退路径漏 Close 时永久 |

### 2.5 锁层次

```
WebRTCManager.RWMutex
      └──> DeviceBroadcaster.Lock (RWMutex)
              ├─ Subscribers map
              ├─ Agent / AgentConfigKey
              ├─ VideoTrack / AudioTrack / CodecKey
              └─ (WIP) CreateMu 串行化 Agent 创建

android.Manager.mu (RWMutex)   —— 独立
      ├─ devices / lastResult / hwCache / nameCache / wifiTargets
      └─ events (最多 500)

WebMaster.UnlockAttemptRecords —— 无锁（P0）
WebMaster.pin / jwtSecret      —— 无锁，启动后基本只读
```

代码中实际遵守 **manager → broadcaster** 的顺序（`NewSubscriber:237-250`、`ensureAgent:320-329`、`setCleanup:703-709`、`GetSubscriber:389-398`），没有发现反向加锁。**未发现遗漏 `Unlock`**：逐条核对 `NewSubscriber`（173/183/198/237/253）、`ensureAgent`（299/302/325/331/340/343/352/373）、`setCleanup`（703/720）及 ADB 各方法，所有分支都成对释放。但存在两类锁问题：

1. **锁内阻塞 I/O**：`ensureAgent:313` 的 `Agent.Close()`、`ensureAgent:349` 的 `InitDriver()` 都在 `manager.Lock` 内执行（scrcpy 启动/重试可能数秒），阻塞所有设备的新会话与清理；ADB 侧更严重（见 P1-09）。
2. **持锁调用会异步回调的对象**：`NewSubscriber:242` 在持 `manager+broadcaster` 两把锁时 `pc.Close()`；Pion 在 goroutine 中执行状态回调，回调随后要拿同一把 `manager.Lock`，虽不会立刻死锁，但会造成"异步删除覆盖新 Subscriber"的时序 bug（P1-01）。

### 2.6 关键结构体

| 结构体 | 位置 | 关键字段 | 所有者/生命周期 |
|---|---|---|---|
| `WebMaster` | `webmaster.go:20-37` | `pin`、`UnlockAttemptRecords`、`jwtSecret`、`devicesDiscovered`、`WebRTCManager` | 进程级单例（由 main 持有） |
| `UnlockAttemptRecord` | `handleUnlock.go:10-14` | `Attempts`、`IsLocked`、`LockUntil` | map 中永久保留，成功才删除 |
| `WebRTCManager` | `webRTCManager.go:87-92` | `broadcasters`、`currentReceiptNumber` | 进程级；设备全部离开时删除条目 |
| `DeviceBroadcaster` | `webRTCManager.go:49-61` | `VideoTrack`、`AudioTrack`、`Agent`、`AgentConfigKey`、`CodecKey`、`Subscribers`、`Lock` | 首次连接创建；最后一个观众离开/清理时删除 |
| `Subscriber` | `webRTCManager.go:37-47` | `PeerConnection`、`rtpSenderVideo/Audio`、`dataChannelOrdered/Unordered`、`onMessageCallback` | 每个浏览器会话一个；仅由 `setCleanup` 删除 |
| `Subscriber` 数据通道字段 | 同上 | 无锁读写 | `setDataChannel` 回调 goroutine 写、Agent 循环/Start 读（P2-02） |
| `sagent.Agent`（外部） | `streamAgent/agent.go` | `driver`、`videoTrack/audioTrack`、`controlCh`、`OnVideoFrame` | 每设备一个；由 `ensureAgent`/`setCleanup` Close |
| `UnlockAttemptRecord` map | `webmaster.go:27` | 按 `ClientIP()` 索引 | 无锁（P0-01） |
| `android.Manager` | `adbmanager.go:94-108` | `devices`、`events`、`stateFile`、`wifiTargets`、`lastResult`、`hwCache`、`nameCache` | 进程级单例，`Start()` 轮询 |
| `ManagedDevice` | `adbmanager.go:51-63` | `Serial`、`HardwareID`、`Name`、`AutoName`、`Transport`、`Address`、`WiFiAddr`、`Status`、`Streaming` | 注册表；持久化到 `devices.json` |
| `Device`/`DeviceInfo` | `device.go:3-17` | 5 个 getter / JSON | 仅被死代码使用 |
| `AgentConfig`（外部） | `streamAgent/types.go` | `DeviceType/ID/IP/Port`、`SDP`、`AVSync`、`UseLocalTimestamp`、`DriverConfig` | 每次 WS 一份；会被 `InitDriver` 原地写入 `deviceID`/`webrtc_codec_level` |

### 2.7 生命周期矩阵（HEAD 实际行为）

| 事件 | PeerConnection | Subscriber map | Agent | Track 缓存 | 结论 |
|---|---|---|---|---|---|
| 正常连接 | 保持 | 加入 | 创建并 Start | 保留 | 正常 |
| 最后一个观众正常断开（PC Failed/Closed） | Close | 删除 | Close + 删除 Broadcaster | 随 Broadcaster 丢弃 | `setCleanup` 负责 |
| 浏览器刷新（关 WS，媒体暂未失败） | **不关闭** | **不删除** | **继续编码（约 5s+25s 后才 Failed）** | 保留 | P1-04 |
| WS 关闭但 PC 仍 Connected | 不关闭 | 不删除 | 继续运行 | 保留 | P1-04 |
| Pion 早退（SDP/codec 错误） | **泄漏**（HEAD） | 未加入 | 未创建 | Broadcaster 可能已建 | P1-02 |
| Start 失败（codec 等待/InitDriver 失败） | 不关闭；`setCleanup` 尚未注册 | **永久残留** | 可能未创建/残留 | 保留 | P1-03 |
| Agent 中途死亡 | 保持（媒体可能已断） | 保留 | `Alive()==false`，无人检测 | 保留 | P1-06 |
| 编解码变化 | 旧 PC 不动 | map 保留 | 旧 Agent 关、新 Agent 建 | **替换 Track，旧观众冻住** | P1-11 |
| 服务退出 | 无处理 | 无处理 | 无处理 | 无处理 | P2-13 |

---

## 3. 功能清单

> 状态定义：**已实现正常** / **已实现有缺陷** / **体验不足** / **未实现** / **死代码**。

| # | 功能 | 状态 | 证据/说明 |
|---|---|---|---|
| 1 | USB 设备热插拔/授权状态跟踪 | 已实现有缺陷 | `adbmanager.go:276-367` 每 2s `adb devices -l`；锁内执行 adb 且无超时（P1-09） |
| 2 | Wi-Fi 设备手动添加/配对/断开 | 已实现有缺陷 | `apiADB.go:64-103`、`adbmanager.go:514-596`；`AddWiFi` 只看 exit code，不校验 "failed to connect" 文本 |
| 3 | Wi-Fi 断线自动恢复 | 未实现 | `wifiTargets` 只写不读（`adbmanager.go:101/127/164/535/562`），注释宣称的"恢复"不存在（P1-10） |
| 4 | 设备自定义名称 + 持久化 | 已实现有缺陷 | `SetName:500-511`、`save:170-185`；写文件非原子、损坏后 `load` 静默丢弃（P2-08） |
| 5 | 设备自动命名（厂商+型号） | 已实现有缺陷 | `resolveAutoNameLocked:445-466`；锁内两次 adb getprop 且无超时 |
| 6 | 设备事件日志（检测/授权/断开） | 已实现正常 | `addEventLocked:679-686`，环形上限 500；但 adb 不可用时状态不更新（P2-08 关联） |
| 7 | 设备列表 API | 已实现有缺陷 | `apiDevices.go:14-52`；错误合并逻辑会 500 掩盖正常设备（P2-01） |
| 8 | Android mDNS 发现 | 死代码 | `android/discovery.go:12-51` 无调用方；路由注释在 `webmaster.go:107` |
| 9 | Linux 桌面条目 | 已实现有缺陷 | `linux/connect.go:5-17` 只探测 ffmpeg 存在；默认被 `HideLocalDesktop` 隐藏；开启后点击失败是已知问题 |
| 10 | 本机 root 模式（免 adb） | 已实现正常 | `utils/localroot.go`、`android/connect.go:26-35`、`handleBacklight.go:170-174` |
| 11 | WebRTC SDP 协商/共享 Track | 已实现有缺陷 | `NewSubscriber:118-258`；正常路径可用，早退泄漏、第 5 人覆盖（P1-01/P1-02） |
| 12 | 多观众（同设备） | 已实现有缺陷 | `MAX_CLIENTS_PER_DEVICE=4` 实为取模覆盖，不是上限拒绝（P1-01） |
| 13 | H.264/H.265 编码选择 | 已实现正常 | `getMimeTypeFromConfig:610-626`、`batchRegisterCodecH264/H265` |
| 14 | H.265 → H.264 自动回退 | 已实现有缺陷 | `handleScreen.go:66-74` 通过 SDP 字符串嗅探；混合浏览器会反复换 Track 冻住对方（P1-11） |
| 15 | AV1 编码 | 未实现（表面注册） | `webRTCManager.go:405-425` 注册 AV1；下游 `streamAgent/streaming.go` 只支持 H264/H265，配置 UI 也未提供 av1 |
| 16 | 音频（Opus） | 已实现有缺陷 | 有 AudioTrack/ServeAudioStream；音频 RTCP 完全丢弃（`webRTCManager.go:747-764`），无音量/静音控制 |
| 17 | DataChannel 触控/键盘/剪贴板控制 | 已实现有缺陷 | `setDataChannel:652-681`；`onMessageCallback`/通道字段无同步；Agent 重建后旧回调仍指向旧 Agent（P1-06） |
| 18 | PLI/关键帧请求（RTCP + WS 0x63） | 已实现有缺陷 | `ListenRTPVideo:725-745`、`handleScreen.go:178-180`；HEAD 捕获旧 `agent`，重建后失效（P1-06） |
| 19 | 剪贴板/文本通知回传 | 已实现正常 | `ensureAgent:358-369` 事件循环；发送错误被忽略（P3） |
| 20 | WS 心跳（20s ping / 50s pong） | 已实现正常 | `handleScreen.go:143-170`；仅在 Start 成功后才启用，协商阶段无读超时（P2-05） |
| 21 | PIN 解锁 + JWT | 已实现有缺陷 | `handleUnlock.go`、`jwt.go`；并发 map、弱密钥、爆破（P0-01/P1-07/P1-08） |
| 22 | PIN 运行时修改/登出/吊销 | 未实现 | `handleSetPIN` 整段注释（`handleUnlock.go:74-83`）；无 logout，token 固定 2h |
| 23 | 受控端黑屏（背光 0） | 已实现有缺陷 | `handleBacklight.go`；重复 off 会丢失原亮度、服务退出不恢复（P2-10） |
| 24 | 统一健康检查/状态/诊断 | 未实现（HEAD） | 无 `/healthz`、`/api/status`、`/api/diagnostics`；见 §6。审计期间 WIP 已新增并接线，见附录 B（未复核） |
| 25 | Agent 看门狗/自动恢复 | 未实现（HEAD） | 无周期检测；只有"下一个新观众"触发 `ensureAgent` 重建（P1-06） |
| 26 | 浏览器/服务端重连、ICE restart、TURN | 未实现 | 无 trickle ICE、无 renegotiation、无 TURN；STUN 硬编码 Google（P2-04） |
| 27 | 优雅停机 | 未实现 | `main.go:47` 只收 SIGINT；`Close()` 空；无 `http.Server.Shutdown`（P2-13） |
| 28 | 指标/结构化日志/审计 | 未实现 | 只有 `log.Printf`；无 metrics、request id、审计日志；PC 状态每次变化都打印（P3） |
| 29 | 单元/集成测试 | 未实现 | 0 个 `*_test.go` |

---

## 4. 问题清单

### P0（崩溃/数据边界失守）

#### P0-01 `handleUnlock` 对 `UnlockAttemptRecords` 无锁并发读写，可触发 Go runtime fatal

- **位置**：`webservice/handleUnlock.go:27`、`:37`、`:43`、`:54`、`:60`、`:71`；map 定义在 `webservice/webmaster.go:27`
- **函数**：`(*WebMaster).handleUnlock`
- **问题**：整个函数对 `wm.UnlockAttemptRecords` 的读、写、delete 都没有任何互斥；Gin 每个请求一个 goroutine，两个并发的 `/api/unlock` 就能同时读写这个普通 map。Go 运行时对并发 map 读写直接 `fatal error: concurrent map read and map write` / `concurrent map writes`，**不可 recover**。
- **证据**（HEAD）：

```go
sIP := c.ClientIP()
var record UnlockAttemptRecord
record, ok := wm.UnlockAttemptRecords[sIP]   // 无锁读
if ok {
    ...
    wm.UnlockAttemptRecords[sIP] = record    // 无锁写
}
...
delete(wm.UnlockAttemptRecords, sIP)         // 无锁删
```

- **影响范围**：整个进程。任意能访问 `/api/unlock` 的客户端（默认无 PIN 时包括任意同网段网页）并发打两次即可让服务崩溃；崩溃后所有串流中断。
- **严重级别**：P0
- **触发条件**：两个以上并发 `POST /api/unlock`。
- **修复方向**：给记录 map 单独加 `sync.Mutex`（或 `sync.Map`）；把"读-改-写"包成临界区；同时给记录加 TTL/上限。

#### P0-02 默认空 PIN + `CheckOrigin` 全放行：任意网页可接管设备

- **位置**：`main.go:21`、`:38-40`；`webservice/webmaster.go:84-87`；`webservice/handleScreen.go:26-30`
- **函数**：`main`、`(*WebMaster).setRouter`、`upgrader.CheckOrigin`
- **问题**：
  1. `-pin` 默认 `""`，且空 PIN 被明确允许；此时 `setRouter` 根本不安装 PIN 中间件，所有 `/api/*`、`/screen/*` 无认证。
  2. WebSocket Upgrader 的 `CheckOrigin` 恒返回 `true`，不校验 `Origin` 是否同源。
  3. `/screen/ws` 接收的 `AgentConfig` 完全由客户端提供（设备类型/ID/IP/端口），服务端不做归属校验。

  三者叠加：用户在同一浏览器打开恶意页面后，该页面 JS 可直接 `new WebSocket("ws://127.0.0.1:8081/screen/ws")`，发送任意 `device_id` 的 SDP，拿到视频并建立 DataChannel 控制真机；无 PIN 时连 cookie 都不需要。HTTPS 页面可能被浏览器按混合内容拦截，但同网段 HTTP 页面、DNS rebinding 或直接脚本客户端仍可命中该端口。

- **证据**（HEAD）：

```go
// main.go
pin := flag.String("pin", "", "initial PIN for web access")
...
if *pin == "" {
    log.Println("Warning: Since v1.3.6, the default PIN is empty, which means no PIN is required ...")
}

// webmaster.go
if wm.pin != "" {              // 空 PIN -> 不安装认证中间件
    log.Println("Enable PIN middleware")
    r.Use(wm.HybridAuthMiddleware())
}

// handleScreen.go
var upgrader = websocket.Upgrader{
    CheckOrigin: func(r *http.Request) bool {
        return true // Allow all origins for development
    },
}
```

- **影响范围**：默认部署下所有已连接 Android 设备（屏幕、触控、按键、剪贴板、背光）可被同网段/本机任意网页完全控制；还可借 `device_id` 逐一枚举。属于"认证边界失守"，不只是功能失效。
- **严重级别**：P0（安全）
- **触发条件**：默认空 PIN（fnOS/APK 均可留空）+ 受害者浏览器访问攻击者页面；即使设置 PIN，`CheckOrigin` 仍让 CSWSH/端口探测更容易。
- **修复方向**：默认强制非空 PIN 或首次启动随机 PIN；`CheckOrigin` 校验 Host/Origin 白名单；给 WS 加短时一次性 ticket；对 `device_id` 做服务端归属校验。

### P1（功能失效/资源泄漏/严重安全）

#### P1-01 `MAX_CLIENTS_PER_DEVICE` 的 receiptNo 取模复用：第 5 个观众覆盖并"异步误删"新会话

- **位置**：`webservice/webRTCManager.go:237-253`（注册）、`:697-723`（清理）；常量 `:33-35`
- **函数**：`(*WebRTCManager).NewSubscriber`、`(*WebRTCManager).setCleanup`
- **问题**：`receiptNo` 在 0..3 循环，第 5 个会话回到 0。代码不是拒绝连接，而是：
  1. 直接 `broadcaster.Subscribers[0].PeerConnection.Close()` 关闭第 1 个观众；
  2. 把新 Subscriber 写入同一个 key 0；
  3. 被关闭 PC 的 `OnConnectionStateChange` 由 Pion 在**新 goroutine** 中异步执行（依赖源码已核对：`go handler(cs)`）；回调仍持有旧 `receiptNo=0`，执行 `delete(broadcaster.Subscribers, 0)` 时删掉的是**刚写入的新 Subscriber**。
  4. 若其余会话在此期间也已被并发清理，`subCount==0` 还会 `Agent.Close()` 并删除整个 Broadcaster（极端并发）。

  结果：第 5 个观众先"挤掉"第 1 个，随后自己的 Subscriber 通常会被旧回调删掉；`handleScreenWS` 在 `Start` 处得到 `subscriber not found`，而它的 PeerConnection 因 `setCleanup` 尚未注册（见 P1-03）而泄漏。第 1 个观众的会话也已关闭。并非"最多 4 个"，而是"第 5 个大概率失败，且可能误杀现有会话/Agent"。

- **证据**（HEAD）：

```go
manager.Lock()
receiptNo := manager.currentReceiptNumber[deviceIdentifier]
broadcaster.Lock.Lock()
if broadcaster.Subscribers[receiptNo] != nil {
    log.Printf("Warning: Overwriting existing subscriber for device %s, receiptNo %d", deviceIdentifier, receiptNo)
    broadcaster.Subscribers[receiptNo].PeerConnection.Close()
}
sub := &Subscriber{ PeerConnection: peerConnection, ... }
broadcaster.Subscribers[receiptNo] = sub
broadcaster.Lock.Unlock()

manager.currentReceiptNumber[deviceIdentifier] = (manager.currentReceiptNumber[deviceIdentifier] + 1) % MAX_CLIENTS_PER_DEVICE
manager.Unlock()
```

```go
// setCleanup: 闭包只捕获 receiptNo，不校验"当前 map 里的是不是自己"
delete(broadcaster.Subscribers, receiptNo)
```

- **影响范围**：单设备；第 5 个观众及其之前的一个观众；极端时序下该设备的 Agent 被关闭，所有观众断流。
- **严重级别**：P1（并发时序下可升级为整设备断流）
- **触发条件**：同一 `deviceIdentifier` 第 5 个并发/先后会话；在 30s ICE 失败窗口内快速刷新 5 次即可。
- **修复方向**：按上限拒绝（`len(Subscribers) >= 4` 返回错误）；receiptNo 只增不复用；清理时比较 `Subscribers[receiptNo] == sub`（或使用 generation/session token）再删。
- **WIP 状态**：工作区已改为"达上限拒绝 + 找空位"，主问题已修；但"按 receiptNo 删除、无身份校验"的残余在 Broadcaster 被删除重建、receiptNo 重新从 0 开始时仍可能出现（见附录 B）。

#### P1-02 `NewSubscriber` 在 PeerConnection 创建后的所有早退路径都不 Close

- **位置**：`webservice/webRTCManager.go:159`（创建 PC）之后，`:201-231`
- **函数**：`(*WebRTCManager).NewSubscriber`
- **问题**：PC 在 `api.NewPeerConnection(config)` 成功后，`AddTrack`、`SetRemoteDescription`、`CreateAnswer`、`SetLocalDescription` 任一步失败都直接 `return "", 0, err`，没有 `peerConnection.Close()`。Pion 的 PC 持有 UDP socket、ICE/DTLS/SCTP goroutine 与端口；每个坏 SDP 都会永久泄漏一份，直到进程退出。攻击者/异常浏览器可反复触发，耗尽 51200-51299 的 100 个端口与内存。
- **证据**（HEAD）：

```go
peerConnection, err := api.NewPeerConnection(config)
...
rtpSenderVideo, err := peerConnection.AddTrack(broadcaster.VideoTrack)
if err != nil {
    log.Printf("Failed to add video track: %v", err)
    return "", 0, err        // PC 未关闭
}
...
if err := peerConnection.SetRemoteDescription(offer); err != nil {
    log.Println("set Remote Description failed:", err)
    return "", 0, err        // PC 未关闭
}
...
if err := peerConnection.SetLocalDescription(answer); err != nil {
    return "", 0, err        // PC 未关闭
}
```

- **影响范围**：单次失败泄漏一个 PC；无认证时是远程可触发的资源耗尽 DoS。
- **严重级别**：P1
- **触发条件**：发送非法/不兼容 SDP、浏览器不支持所选 codec、端口耗尽导致后续步骤失败。
- **修复方向**：`defer func(){ if !success { pc.Close() } }()`，并在成功注册后再置位。
- **WIP 状态**：工作区已加 `negotiated` + defer Close，已修。

#### P1-03 `Start` 失败时没有清理订阅者，PC/槽位永久泄漏

- **位置**：`webservice/handleScreen.go:117-122`；`webservice/webRTCManager.go:260-296`、`:287`
- **函数**：`(*WebMaster).handleScreenWS`、`(*WebRTCManager).Start`
- **问题**：`setCleanup(sub.PeerConnection, ...)` 是在 `Start` 内部、且必须在 `ensureAgent` 成功之后才注册（`:287`）。如果 `ensureAgent` 因 codec 等待 10s 超时、`InitDriver` 失败、或 Broadcaster 已被并发清理而返回错误：
  - `Start` 直接返回，`setCleanup` 不会执行；
  - `handleScreenWS` 收到错误后直接 `return`（只 `defer conn.Close()`），既不 `pc.Close` 也不从 `broadcaster.Subscribers` 删除；
  - 该 Subscriber 永久留在 map 中，占用 4 个名额之一；它的 PC 仍活着（或至少对象泄漏），后续观众达到上限后会被拒绝/覆盖（P1-01）。

- **证据**（HEAD）：

```go
err := manager.ensureAgent(deviceIdentifier, receiptNo, agentConfig)
if err != nil {
    ...
    return fmt.Errorf("failed to ensure agent: %v", err)   // 未清理 sub
}
...
go ListenRTPVideo(...)
go ListenRTPAudio(...)
manager.setCleanup(sub.PeerConnection, ...)   // 只有走到这里才注册清理
```

```go
// handleScreenWS
err = wm.WebRTCManager.Start(deviceIdentifier, receiptNo, config)
if err != nil {
    log.Printf("Failed to start WebRTC session ...")
    conn.WriteJSON(...)
    return      // 无 pc.Close / 无 RemoveSubscriber
}
```

- **影响范围**：单设备槽位；4 次失败后该设备再也无法新建会话（直到进程重启/该 Subscriber 的 PC 自己 Failed——但它没有 handler，不会触发清理）。
- **严重级别**：P1
- **触发条件**：scrcpy 启动失败（设备掉线、端口忙、权限不足）、浏览器 codec 协商卡住、并发清理竞争。
- **修复方向**：在 `handleScreenWS` 的 `defer` 中无条件调用统一的 `RemoveSubscriber(deviceIdentifier, receiptNo)`（幂等）；或让 `NewSubscriber` 成功后立即注册清理，不依赖 `Start`。
- **WIP 状态**：15:10 快照中 `handleScreenWS` 已引入 `release` defer，Start 失败会调用 `RemoveSubscriber`，主问题已修；多观众时 PC 关闭延迟仍在（见附录 B）。

#### P1-04 浏览器刷新/WS 断开后不释放服务端资源，Agent 空转并占满名额

- **位置**：`webservice/handleScreen.go:172-181`；`webservice/webRTCManager.go:697-723`
- **函数**：`(*WebMaster).handleScreenWS`、`(*WebRTCManager).setCleanup`
- **问题**：WS 读循环退出（浏览器刷新/关闭标签/网络断）时，handler 只是 `return`；没有关闭 PeerConnection，也没有从 `Subscribers` 删除。清理完全依赖 Pion 的 `OnConnectionStateChange`，而它只在 **Failed/Closed** 时清理，**不处理 Disconnected**。按 Pion 默认值：ICE 约 5s 进 Disconnected、再约 25s 进 Failed，即刷新后最坏约 30s 内 scrcpy/编码器继续跑、名额继续被占。快速刷新 5 次就会撞上 P1-01 的覆盖/拒绝逻辑。
- **证据**（HEAD）：

```go
for {
    messageType, payload, err := conn.ReadMessage()
    if err != nil {
        log.Printf("WebSocket signaling channel closed for device %s: %v", deviceIdentifier, err)
        return          // 仅 conn.Close()（defer），PC/Subscriber 不动
    }
    ...
}
```

```go
pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
    if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
        pc.Close()
        ...
        delete(broadcaster.Subscribers, receiptNo)
```

- **影响范围**：所有设备的刷新/断线场景；"空转"期间 CPU/编码器/网络持续占用；名额被僵尸会话占用。
- **严重级别**：P1（体验+资源；与 P1-01 叠加会功能失效）
- **触发条件**：刷新页面、关闭标签、切后台、Wi-Fi 抖动。
- **修复方向**：WS handler `defer` 中显式 `RemoveSubscriber` + `pc.Close`；处理 `Disconnected`（宽限期后关闭）；给会话加空闲超时。
- **WIP 状态**：工作区已新增 `RemoveSubscriber` 并在 `handleScreenWS` 的 defer 中接线（15:10 快照）；但多观众时只删 map 不关 PC、协商循环仍无实际 deadline（见附录 B）。

#### P1-05 Agent 重建与 Broadcaster 删除竞态：产生永久存活的"孤儿 Agent"

- **位置**：`webservice/webRTCManager.go:317-355`（先释放 manager 锁等 codec）、`:697-723`（可删除 Broadcaster）
- **函数**：`(*WebRTCManager).ensureAgent`、`(*WebRTCManager).setCleanup`
- **问题**：`ensureAgent` 在 `:331` 释放 `manager.Lock` 后调用 `WaitAndGetFinalCodecParams(pc)`（最长 10s）；期间最后一个观众的 PC 可能失败，`setCleanup` 拿到锁、删除 Subscriber、`Agent.Close()`（此时 `broadcaster.Agent` 还是 nil）、删除 `broadcaster` 和 `currentReceiptNumber`。随后 `ensureAgent` 重新拿锁，把 Agent 写到**已经从 manager map 移除的 broadcaster 对象**上、执行 `InitDriver`、启动 `Agent.Start()` 与事件循环。这个 Agent 不再被任何 map 引用，永远没有 `Close()` 的调用者 → scrcpy 进程/goroutine/驱动连接永久泄漏。
- **证据**（HEAD）：

```go
manager.Unlock()                                   // 331
finalCodec, err := WaitAndGetFinalCodecParams(pc)  // 最长 10s，期间无人保护 broadcaster
...
manager.Lock()                                     // 340
if broadcaster.Agent != nil { ... }                // 只检查 Agent，不检查 broadcaster 是否还在 map 中
broadcaster.Agent = agent
...
go agent.Start()                                   // 孤儿从此开始跑
```

- **影响范围**：单设备；每次"连接过程中取消/断线"都可能泄漏一个 scrcpy 会话与驱动 goroutine；累积后 CPU/内存/设备连接数持续上涨。
- **严重级别**：P1
- **触发条件**：`WaitAndGetFinalCodecParams`/`InitDriver` 期间观众退出（刷新、关闭、PC 失败）。
- **修复方向**：重新拿锁后校验 `manager.broadcasters[id] == broadcaster` 且仍有 subscriber；否则 `agent.Close()` 并返回；Broadcaster 删除与 Agent 创建共用同一把 per-device 锁（WIP 的 `CreateMu` 尚未覆盖 `RemoveSubscriber`）。

#### P1-06 Agent 死亡无人检测；重建后旧观众的 PLI/控制仍指向旧 Agent

- **位置**：`webservice/webRTCManager.go:307-315`（仅新会话触发检查）、`:284-285`、`:290`；`webservice/handleScreen.go:123-128`
- **函数**：`ensureAgent`、`Start`、`handleScreenWS`
- **问题**：
  1. `Alive()` 只在**新的** `Start` 调用 `ensureAgent` 时检查。已经在观看的会话中 scrcpy 崩溃/断线后，没有任何 watchdog 去重建、通知或关闭；视频静默冻结，PC 仍显示 Connected，用户只能自己刷新。
  2. 即使下一个新观众触发了重建，`Start` 里 `go ListenRTPVideo(sub.rtpSenderVideo, agent)` 与 `sub.setDataChannelCallback(agent.HandleEvent)` 捕获的是**Start 当时的 agent 指针**。旧观众的 PLI 与输入事件继续发给已经 `Stop()` 的旧 Agent，新 Agent 收不到 → 关键帧请求与触控/键盘在重建后失效。
- **证据**（HEAD）：

```go
// 只有在下一个 Start 才检查
if broadcaster.Agent != nil && (!broadcaster.Agent.Alive() || ...) {
    broadcaster.Agent.Close()
    broadcaster.Agent = nil
}
...
go ListenRTPVideo(sub.rtpSenderVideo, agent)   // agent 是值捕获
...
sub.setDataChannelCallback(agent.HandleEvent)  // 回调绑定旧 agent
```

- **影响范围**：所有"Agent 中途死亡后继续观看/新观众加入"的设备；画面冻结、输入失效且无恢复入口。
- **严重级别**：P1
- **触发条件**：scrcpy server 退出、USB 拔出、设备编码器错误、隧道断。
- **修复方向**：周期看门狗（检测 `Alive()`/帧计数器停滞）；PLI/控制回调改为每次解析 `broadcaster.currentAgent()`（WIP 已对 PLI 做了这件事，控制回调仍未改）；重建后主动向观众发通知并请求关键帧。

#### P1-07 JWT 密钥可预测、不可吊销，Cookie 无 Secure

- **位置**：`webservice/webmaster.go:48`；`webservice/jwt.go:18-34`；`webservice/handleUnlock.go:69`
- **函数**：`New`、`(*WebMaster).GenerateToken`、`handleUnlock`
- **问题**：
  1. `jwtSecret = []byte(time.Now().String())`。`time.Now().String()` 含纳秒与单调时钟，进程启动时间可从服务日志/`Date` 头/重启行为大致推断；HS256 密钥强度远低于随机 32 字节，离线爆破/猜测风险实质存在。
  2. 每次重启换密钥 → 所有已登录会话失效（体验问题）；同一进程内密钥不变且**没有任何吊销机制**，泄露的 token 在 2h 内始终有效。
  3. Cookie `Secure=false`，在 HTTP 明文下传输；PIN 与 token 都可被同网段嗅探。
- **证据**（HEAD）：

```go
wm.jwtSecret = []byte(time.Now().String())
...
expirationTime := time.Now().Add(2 * time.Hour)
claims := &CustomClaims{Role: "admin", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: ..., Issuer: "webscreen"}}
token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
tokenString, err := token.SignedString(wm.jwtSecret)
...
c.SetCookie("auth_token", token, 3600*2, "/", "", false, true)  // secure=false
```

- **影响范围**：启用 PIN 的部署；token 伪造 = 管理员权限（可控制全部设备）；HTTP 部署下 token 可被嗅探。
- **严重级别**：P1（安全）
- **触发条件**：PIN 非空；攻击者能观察启动时间或做离线猜测；或同网段嗅探。
- **修复方向**：启动时生成/持久化 32B 随机密钥（`crypto/rand`）；支持 token 版本/吊销；`Secure` 依部署可配；LAN 场景至少文档化风险并推荐反代 TLS。
- **WIP 状态**：工作区已改为 `loadOrCreateJWTSecret()`（持久化随机密钥），主问题已修；吊销/`Secure` 仍未处理。

#### P1-08 PIN 爆破防护可被 `X-Forwarded-For` 绕过，且无全局限制

- **位置**：`webservice/handleUnlock.go:25-47`、`:57-61`；`webservice/webmaster.go:130`
- **函数**：`handleUnlock`
- **问题**：
  1. 限流键是 `c.ClientIP()`。Gin 默认 `trustedProxies=0.0.0.0/0`、`ForwardedByClientIP=true`（已核对 `gin@v1.12.0` 源码），`ClientIP()` 会直接信任 `X-Forwarded-For`/`X-Real-IP`。攻击者每次请求换一个 XFF 值即可无限次尝试 6 位 PIN。
  2. 没有任何全局/进程级速率限制、指数退避或延迟；`req.PIN != wm.pin` 是非常量时间比较。
  3. 记录只增不减（成功才 delete），XFF 随机化还会让 map 无限增长（与 P0-01 同源）。
  4. `leftTries` 首次失败显示 5（实际剩 4），存在差一；第 6 次请求即使 PIN 正确也会先被锁 10 分钟（逻辑上是"5 次失败后锁"，但提示与行为不一致）。
  5. PIN 在启动日志中明文打印：`log.Printf("PIN set to: %s", pin)`（`webmaster.go:130`）。
- **证据**（HEAD）：

```go
sIP := c.ClientIP()
...
if req.PIN != wm.pin {
    c.JSON(200, gin.H{"result": "failed", "message": "Incorrect PIN", "leftTries": 5 - record.Attempts})
    record.Attempts++
    wm.UnlockAttemptRecords[sIP] = record
    return
}
```

- **影响范围**：启用 PIN 的部署；6 位 PIN 可被分布式/伪造 IP 暴力破解；日志泄露 PIN。
- **严重级别**：P1（安全）
- **触发条件**：攻击者能访问 HTTP 端口；XFF 可伪造。
- **修复方向**：`SetTrustedProxies` 收紧/关闭；增加全局令牌桶与指数退避；恒定时间比较；成功/失败都记录审计；PIN 不打印。
- **WIP 状态**：工作区已加 `unlockMu`、`crypto/subtle` 与持久 JWT，部分修复；截至 15:10 快照仍未见 `SetTrustedProxies`，XFF 绕过与并发丢失更新仍在。

#### P1-09 ADB Manager 在持有全局锁时同步执行无超时的 adb 命令

- **位置**：`webservice/android/adbmanager.go:289-290`（poll 持锁）、`:303`、`:410`、`:433-434`、`:454-455`、`:257-268`（无 context 的 exec）
- **函数**：`(*Manager).poll`、`hardwareID`、`resolveAutoNameLocked`、`runADB`
- **问题**：`poll()` 在 `m.mu.Lock()` 之后调用 `hardwareID()`（内部 `adb -s <serial> shell getprop ro.serialno`）与 `resolveAutoNameLocked()`（再两次 `getprop`），这些 `exec.Command` 没有 context/timeout。只要有一台设备 adb 无响应（Wi-Fi 掉线、USB 半死、adb server 卡住），`poll` 就会**永久持有 `m.mu`**：
  - 所有 `/api/adb/*`、`/api/device/list`（走 `legacyDevices`→`Snapshot`→`m.mu.RLock`）全部阻塞；
  - 轮询 goroutine 不再继续，热插拔/授权状态不再更新；
  - HTTP 请求没有超时，会一直挂住。
  同时 `poll` 每 2s 至少 spawn 一次 `adb devices -l`（约 43,200 次/天），每台新设备再 spawn 3 次 getprop，属于持续进程开销。
- **证据**（HEAD）：

```go
func (m *Manager) poll() {
    found, err := ListADBDevices()
    ...
    m.mu.Lock()
    defer m.mu.Unlock()
    ...
    hw := m.hardwareID(d.Serial)      // 持锁执行 adb，且无 timeout
    ...
}

func runADB(args ...string) (string, error) {
    ...
    cmd := exec.Command(adbPath, args...)   // 无 context / 无 timeout
    out, err := cmd.CombinedOutput()
```

- **影响范围**：所有 Android 设备管理 API、设备列表、控制台页面；一台坏设备可拖垮整个 ADB 管理面。
- **严重级别**：P1
- **触发条件**：任一 adb 设备在 getprop 时无响应；adb server 卡死。
- **修复方向**：`exec.CommandContext` + 每命令 3-5s 超时；不要在锁内执行 adb（先采集快照，锁外执行，再回写）；`hardwareID` 用更轻量的缓存/批量查询；把轮询间隔/超时做成配置。
- **WIP 状态**：截至 15:10 快照 `adbmanager.go` 未修改，此问题仍在。

#### P1-10 Wi-Fi 自动重连只在注释里存在，`wifiTargets` 是只写数据

- **位置**：`webservice/android/adbmanager.go:100-101`、`:127`、`:163-165`、`:535`、`:562`；`:188-203` 的启动注释
- **函数**：`(*Manager).Start`、`AddWiFi`、`load`
- **问题**：注释宣称"USB 断开后用 WiFi 恢复"、"无线重连都由它跟踪"，但 `wifiTargets` 只在 `load()`（`:164`）、`AddWiFi`（`:535`）、`RemoveDevice`（`:562`）写入/删除，**没有任何读取点**。`poll()` 不会遍历 `wifiTargets` 去 `adb connect`。因此：
  - 服务重启后，`devices.json` 里持久化的 Wi-Fi 设备只以 `DISCONNECTED` 出现在列表里；
  - adb server 重启/网络抖动后，无线设备不会自动重连，需要用户手动再添加；
  - `Start()` 注释中的"无线恢复"是虚假能力。
- **证据**（HEAD）：

```go
// Start 注释
// 统一设备管理器：USB 热插拔、RSA 授权状态与无线重连都由它跟踪。
...
m.wifiTargets[address] = address   // 只在 AddWiFi 写
...
delete(m.wifiTargets, addr)        // 只在 RemoveDevice 删
```

- **影响范围**：所有 Wi-Fi 接入设备；重启/断线后需要人工恢复。
- **严重级别**：P1（宣称能力缺失，影响无人值守）
- **触发条件**：服务重启、adb server 重启、Wi-Fi 短暂断开。
- **修复方向**：在 poll 中对 `wifiTargets` 做限速重连（带 backoff），或删除该字段与注释，明确"不自动重连"。
- **WIP 状态**：截至 15:10 快照 `adbmanager.go` 未修改，此问题仍在。

#### P1-11 编解码变化会替换共享 Track，导致已连接观众永久冻屏

- **位置**：`webservice/webRTCManager.go:172-197`；`webservice/handleScreen.go:66-74`
- **函数**：`NewSubscriber`、`handleScreenWS`（codec fallback）
- **问题**：Track 缓存键是 `deviceIdentifier + codecKey`，但缓存结构仍按 `deviceIdentifier` 存一个 Broadcaster。`codecKey` 变化时，代码把 `broadcaster.VideoTrack/AudioTrack` 替换成新 Track，**已在 `Subscribers` 中的旧观众不会关闭、也不会迁移**——他们的 RTPSender 仍绑定旧 Track，而 Agent 向新 Track 写帧，旧观众画面冻结。典型触发：同一设备先被 Safari（H.265）观看，再被 Chrome（不支持 H.265 → fallback H.264）观看；或反过来。每次混合连接都重建 Track/Agent，两个浏览器互相把对方冻住。
- **证据**（HEAD）：

```go
if exists && broadcaster.CodecKey != codecKey {
    log.Printf("[webrtc] codec changed for %s: %s -> %s, recreating tracks", ...)
    exists = false            // 没有关闭旧 Subscribers
}
if !exists {
    videoTrack, audioTrack := createAVTrack(...)
    ...
    broadcaster.VideoTrack = videoTrack   // 旧观众仍绑定旧 track
    broadcaster.AudioTrack = audioTrack
    broadcaster.CodecKey = codecKey
}
```

- **影响范围**：同设备的混合浏览器/编解码会话；旧观众静默冻屏，无提示。
- **严重级别**：P1（常见组合下核心功能失效）
- **触发条件**：同一 deviceIdentifier 上先后/同时出现不同 `video_codec`（Chrome+Safari 是最常见）。
- **修复方向**：按 (device, codec) 维度缓存 Broadcaster/Track；或 codec 变化时关闭所有旧 Subscriber 并让浏览器重连；或限制单设备只允许一种 codec 并主动通知。

#### P1-12 协商阶段无超时：未完成连接的会话可长期占用名额/UDP 端口

- **位置**：`webservice/handleScreen.go:103-115`；`webservice/webRTCManager.go:226-234`、`:118-163`
- **函数**：`handleScreenWS`、`NewSubscriber`
- **问题**：
  1. `NewSubscriber` 在注册 Subscriber **之前**就 `NewPeerConnection` 并 `<-gatherComplete`；`handleScreenWS` 随后以 1s 间隔轮询 `ConnectionState()`，只在 Failed/Closed/Connected 时退出，**没有总超时**。攻击者只要建立 WS、发送合法 SDP、不设置 answer，就能让 PC 停在 New/Connecting，永久占用一个 handler、一个 PC、一个 UDP 端口（ICE 不发起时不会自动失败）。
  2. 该 Subscriber 在 `NewSubscriber` 返回时已写入 map（占 4 个名额），但 `Start`/`setCleanup` 尚未执行；即使浏览器之后掉线，也没有清理 handler。
  3. `deviceIdentifier` 由客户端任意构造，攻击者可用不同 ID 创建无限多 PC（无全局上限），先耗尽 51200-51299 的 100 个端口，再让正常用户无法协商。
- **证据**（HEAD）：

```go
for {
    switch sub.PeerConnection.ConnectionState() {
    case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
        ...
        return
    case webrtc.PeerConnectionStateConnected:
        break Loop
    default:
        time.Sleep(1 * time.Second)     // 没有 deadline
    }
}
```

- **影响范围**：单设备名额、全进程 UDP 端口；默认可被未认证远程触发。
- **严重级别**：P1（DoS）
- **触发条件**：WS 握手后不完成 ICE/answer；或使用随机 deviceIdentifier 批量连接。
- **修复方向**：协商阶段加 10-15s 总超时；超时即 Close PC + 删 Subscriber；把 PC 创建放到名额检查之后（或先占位再建 PC）；全局会话上限与按 IP 限速。
- **WIP 状态**：15:10 快照的 `handleScreenWS` 注释称"bounded timeout"，但循环只检查 request context + 200ms sleep，没有实际 deadline；问题仍在。

### P2（体验/可靠性/中危安全）

| ID | 文件:行号 | 函数 | 问题 | 影响范围 | 级别 |
|---|---|---|---|---|---|
| P2-01 | `webservice/apiDevices.go:19-49` | `handleListDevices` | `err` 在 Android 与 Linux 两段之间复用：Android 出错但 Linux 成功时仍返回 500（丢掉 Linux 设备）；Android 成功但 Linux 出错时也 500（丢掉 Android 设备）。另外在 `devicesDiscoveredMu.RLock` 内执行 adb/`LookPath`，锁与数据无关 | 设备列表 API 可用性 | P2 |
| P2-02 | `webservice/webRTCManager.go:194-206`、`:249`、`:652-681`、`:683-695` | `NewSubscriber`、`setDataChannel`、`setDataChannelCallback` | `broadcaster.VideoTrack/AudioTrack` 在 `:198` 解锁后被无锁读取，而 `:194` 可能在并发 codec 变化时写入；`dataChannelOrdered/Unordered`、`onMessageCallback` 由 Pion 回调 goroutine 写、由 Start/事件循环读，均无同步（开启 `-race` 可检出数据竞争） | 并发会话；极端下 nil/旧 track | P2 |
| P2-03 | `webservice/webRTCManager.go:579-608` | `WaitAndGetFinalCodecParams` | `params.Codecs[0]` 未判空，`Codecs` 为空时 index panic（在 HTTP handler goroutine 内，Gin 可 recover，但会话失败）；只取第一个 codec，可能不是浏览器最终选择的 profile；500ms×最多 10s 忙等 | 协商失败/选错 profile 导致编码器起不来 | P2 |
| P2-04 | `webservice/webRTCManager.go:19-21`、`:153-157`、`:766-769` | `NewSubscriber` | STUN 硬编码 `stun.l.google.com:19302`（同时存在未使用的 `STUN_SERVER` 常量）；无 TURN、无配置项；UDP 端口范围固定 100 个（51200-51299），多设备/多观众时易冲突；中国大陆网络下 Google STUN 常不可达，收集延迟/隐私外联 | NAT 穿透、离线部署、端口耗尽 | P2 |
| P2-05 | `webservice/handleScreen.go:53`、`:95`、`:138`、`:149` | `handleScreenWS` | `conn.SetReadLimit(64*1024)` 在读完第一个 `AgentConfig` 之后才设置，首个 JSON 无大小限制（内存 DoS）；`WriteJSON` 无写 deadline，慢客户端可长期阻塞 handler；协商阶段没有 pong/read deadline | 未认证/慢客户端 DoS | P2 |
| P2-06 | `webservice/handleScreen.go:77`、`:83`；`webservice/webRTCManager.go:66-85` | `handleScreenWS`、`agentConfigKey` | `deviceIdentifier` 直接拼接客户端提供的 `DeviceType/DeviceID/DeviceIP/DevicePort`，无规范化/校验；同一台设备用不同 IP/端口写法规避 Track/Agent 复用，创建多个 scrcpy Agent；也不校验设备是否属于当前用户 | 资源放大、同设备重复编码 | P2 |
| P2-07 | `webservice/android/adbmanager.go:637-665` | `RescanUSB` | 直接 `adb kill-server` + `start-server`，不检查当前是否有活跃 scrcpy/WebRTC 会话；会打断所有正在进行的串流；请求同步执行且无超时 | 所有正在观看的会话 | P2 |
| P2-08 | `webservice/android/adbmanager.go:170-185`、`:151-168` | `save`、`load` | `os.WriteFile` 非原子（无 temp+rename），掉电/崩溃可留下半截 JSON；`load` 解析失败只打日志并返回空注册表，所有自定义名称/无线地址丢失，无备份/修复；`devices.json` 0644 | 持久化数据丢失 | P2 |
| P2-09 | `webservice/android/adbmanager.go:550-571`、`:599-632` | `RemoveDevice`、`Reconnect` | USB 设备从注册表删除后仍在 `adb devices` 中，2s 后 poll 会重新加回；`Reconnect` 对 USB 只是清 `hwCache` 并返回 `nil`，UI 会显示成功但设备并未重连；`RemoveDevice` 的 disconnect 在解锁后执行，poll 可能先跑并重建条目 | 设备管理操作"看起来成功但无效" | P2 |
| P2-10 | `webservice/handleBacklight.go:26-40`、`:42-73`、`:198-223` | `handleBacklight`、`backlightOffScript` | 重复 `off` 会先 `: > "$prev"` 清空记录，之后循环看到 `cur=0` 全部 `continue`，原亮度丢失；再次 `on` 只能回退到 `max_brightness`。服务退出/崩溃时没有任何恢复逻辑，设备可能停在黑屏。并发 off/on 无互斥 | 受控端屏幕亮度/隐私状态 | P2 |
| P2-11 | `webservice/android/adbmanager.go:668-677`；`handleScreen.go:133-134` | `MarkStreaming` | 通过 `Serial/Address/Name/AutoName/DisplayName` 的字符串相等猜测设备；重名设备（同型号自动名称）会标错；多标签页时任一标签退出就 `false`，另一个仍在串流却显示未串流 | 控制台状态显示 | P2 |
| P2-12 | `webservice/webmaster.go:134-148`、`:150-155`；`main.go:47-58` | `Serve`、`Close`、`main` | `http.ListenAndServe` 无 `ReadHeaderTimeout/IdleTimeout/WriteTimeout`；只监听 SIGINT，SIGTERM 不触发 `Close`；`Close` 空实现，不关闭 HTTP server/Agent/PC/ADB 轮询；`log.Fatalf` 在 goroutine 中直接退出进程 | 停机数据/资源、Slowloris | P2 |
| P2-13 | `webservice/webmaster.go:130` | `SetPIN` | 明文打印 PIN 到日志；`log.Fatalf`/启动脚本也会让 PIN 出现在进程参数中 | PIN 泄露（日志/ps） | P2 |
| P2-14 | `webservice/handleScreen.go:26-30` | `upgrader.CheckOrigin` | 即使设置 PIN，Origin 仍全放行；配合 Cookie 默认 SameSite=Lax 虽能阻挡多数跨站 WS，但同站子域/反代场景仍可 CSWSH，且放行任意 Origin 让端口探测/自动化更容易 | WebSocket 安全边界 | P2 |
| P2-15 | `webservice/handleBacklight.go:96-130` | `resolveSerial` | 解析顺序为"原样→按 `_` 分段→包含→仅一台在线时直接用"；分段/包含都可能匹配到错误串号，`len(online)==1` 时会把发往 A 的请求作用到唯一在线的 B；结果是黑屏/亮屏操作打到错误设备 | 背光控制安全/体验 | P2 |

### P3（清理/可维护性/低危）

| ID | 文件:行号 | 函数 | 问题 | 影响范围 | 级别 |
|---|---|---|---|---|---|
| P3-01 | `webservice/webSocketManager.go:1-189` | `NewWebSocketManager` / `NewSubscriber` / `setCleanup` | 整个 `WebSocketManager` 无任何构造/调用点（死代码）。若未来接线，它复制了 WebRTCManager 的取模覆盖 bug（`:59`），且 `setCleanup` 为空（`:164-167`），Subscribers 永不删除。 | 死代码/误导性维护 | P3 |
| P3-02 | `webservice/deviceDiscovery.go:1-27` | `AndroidDevicesDiscovery`（已整体注释） | 整文件被注释；`wm.devicesDiscovered`、`devicesDiscoveredMu`、`pauseDiscovery` 仅被死代码/占位使用。 | 可维护性 | P3 |
| P3-03 | `webservice/apiDevices.go:54-64` | `handleListDevicesDiscoveried` | `handleListDevicesDiscoveried` 无路由（`webmaster.go:107` 已注释），且其锁获取对 `handleListDevices` 也无实际作用。 | 死代码 | P3 |
| P3-04 | `webservice/webmaster.go:21-24`、`:41`、`:105-108`、`:135-137`、`:151-154` | `WebMaster` 结构 / `setRouter` / `Serve` / `Close` | 大段注释：`WSConns`、`ScreenSessions`、`AndroidDevicesDiscovery`、`generalConfigDescription`、`discovery`、`setPIN`、`Close` 循环。 | 可维护性 | P3 |
| P3-05 | `webservice/webRTCManager.go:99-114`、`:135-140`、`:755-762`、`:766-769`、`:50`、`:41` | `NewWebRTCManager` / `NewSubscriber` / `ListenRTPAudio` | 注释掉的 30s 调试 goroutine、playout-delay 注册、音频 RTCP 处理；未使用的 `STUN_SERVER` 常量、`DeviceBroadcaster.PayloadType` 字段、`dataChannelReady` 注释。 | 可维护性 | P3 |
| P3-06 | `webservice/handleScreen.go:79-81`、`:184-192`；`webservice/handleUnlock.go:74-83` | `handleScreenWS` / `removeScreenSession` / `handleSetPIN` | 注释掉的 deviceIdentifier hash、`removeScreenSession`、`handleSetPIN`。 | 死代码 | P3 |
| P3-07 | `webservice/android/connect.go:12-21`；`webservice/android/discovery.go:12-51`；`webservice/linux/connect.go:5-17` | `ExecADB` / `FindAndroidDevices` / `GetDevices` | `ExecADB` 无调用（与 `sdriver/scrcpy` 的 `ExecADB` 重复）；`FindAndroidDevices` 无调用；`linux.GetDevices` 仅按 ffmpeg 存在返回 `"Linux Desktop"`，Status 用 `"active"` 与其他 `"connected"` 不一致。 | 死代码/重复 | P3 |
| P3-08 | `utils/bufferdReadWriteCloser.go:1-30` | `BufferedReadWriteCloser.Read/Write/Close` | 全文件无调用点。 | 死代码 | P3 |
| P3-09 | `webservice/device.go:3-9` | `Device`（接口） | `Device` 接口只服务于已死的 `devicesDiscovered`。 | 死代码 | P3 |
| P3-10 | `webservice/webRTCManager.go:456-536`、`:538-577` | `batchRegisterCodecH264` / `batchRegisterCodecH265` | H.264 注册 4 段几乎相同的代码块、H.265 2 段；第一个 `RegisterCodec`（`:463`）的错误被后续 `err =` 覆盖、从未被检查，`:494` 检查的是第二次调用的结果，诊断信息可能指向错误的那一段。 | 诊断信息/可维护性 | P3 |
| P3-11 | `webservice/webRTCManager.go:628-650` | `createAVTrack` / `NewSubscriber` | `createAVTrack` 两个 Track 独立失败；只要一个成功就继续，另一个为 nil，`AddTrack(nil)` 会在 Pion 内 `track.Kind()` 处 panic（HTTP goroutine 内可被 Gin recover，但会话失败）。 | 潜在 panic/会话失败 | P3 |
| P3-12 | `webservice/handleUnlock.go:57-61` | `handleUnlock` | `leftTries` 首次失败显示 5（实际剩 4），差一；`5 - record.Attempts` 可读性差。 | 提示错误 | P3 |
| P3-13 | `webservice/handleUnlock.go:29-47` | `handleUnlock` | 锁定在"第 6 次请求"才写入，且该次不校验 PIN；过期记录清理依赖下一次请求；记录无上限。 | 安全/体验 | P3 |
| P3-14 | `webservice/android/adbmanager.go:514-547` | `AddWiFi` | 注释说"释放锁之后调用 poll"，实际 `go m.poll()` 在 defer 解锁前执行（不会死锁，但注释误导）。 | 注释误导 | P3 |
| P3-15 | `webservice/android/adbmanager.go:599-632` | `Reconnect` | `Reconnect` 连续两次 `m.mu.Lock/Unlock`（`:615-620`）无必要；USB 分支返回值 nil 但实际未做任何恢复。 | 功能误导 | P3 |
| P3-16 | `utils/adb.go:18-50`、`:52-86` | `GetADBPath` / `downloadADB` / `unzipADB` | 运行时从 Google 下载 adb 到当前目录并执行：无版本/哈希校验、无 HTTP 超时、未检查 `resp.StatusCode`、并发调用会重复下载/写同名文件；优先执行 CWD 下的 `adb` 有 PATH 劫持/误执行风险。 | 供应链/部署环境 | P3 |
| P3-17 | `utils/localroot.go:9-18` | `SetLocalRootMode` / `IsLocalRootMode` | 全局 `localRootMode` 无同步；正常启动在 goroutine 前设置，但作为公开 API 长期有 race 隐患。 | 并发（潜在） | P3 |
| P3-18 | `webservice/handleScreen.go:32-39` | `randomString` | `randomString` 用 `math/rand` 生成 track/stream ID；无安全用途，但命名暗示随机性，建议 `crypto/rand`/UUID 或明确注释。 | 随机性质量 | P3 |
| P3-19 | `webservice/webmaster.go:66-71` | `setRouter` | 全局 `no-store` 使所有静态资源每次刷新重下；对 fnOS 局域网影响有限，但属于用缓存头解决升级问题的权宜手段。 | 缓存/带宽 | P3 |
| P3-20 | 全仓库 | （全仓库，无对应函数） | 0 个测试；核心会话/锁/清理逻辑完全依赖人工验证。 | 质量保障 | P3 |

---

## 5. 生命周期与并发专项

### 5.1 锁审计结论（含 unlock 遗漏检查）

| 函数 | 加锁 | 释放点 | 结论 |
|---|---|---|---|
| `NewSubscriber` | `manager.Lock:173`、`:237`；`broadcaster.Lock:239` | `:183`、`:198`、`:250`、`:253` | 无遗漏；但 `:242` 在双锁内 `pc.Close()`（异步回调可能等待 manager 锁） |
| `ensureAgent` | `manager.Lock:299`、`:340`；`broadcaster.Lock.RLock:320` | `:302`、`:325`、`:331`、`:343`、`:352`、`:373` | 无遗漏；但 `:313`、`:349` 持锁执行 `Close`/`InitDriver`（秒级阻塞） |
| `setCleanup` | `manager.Lock:703`；`broadcaster.Lock:706` | `:709`、`:720` | 无遗漏；异步回调中 `pc.Close()` 在加锁前 |
| `GetSubscriber` | `manager.RLock:389`；`broadcaster.RLock:395` | defer | 正常 |
| `NewSubscriber`（死代码 WS 版） | `manager.Lock:38`；`broadcaster.Lock:48` | `:57`、`:60` | 无遗漏，但无 cleanup |
| `AddWiFi` | `m.mu.Lock:522`、`:533` | `:524`、defer `:566` | 无遗漏；`go m.poll()` 在 defer 前，但只阻塞新 goroutine |
| `RemoveDevice` | `:551`、`:590` 等 | 手动 `:553/566/582/594` 等 | 无遗漏 |
| `Reconnect` | `:600`、`:615`、`:618`、`:624` | 手动 | 无遗漏，重复加锁可简化 |
| `RescanUSB` | `:638`、`:644`、`:650`、`:655`、`:661` 等 | 手动 | 无遗漏；持锁调 `runADB` 仍是阻塞源 |

**结论**：本层没有"忘记 Unlock"的直接缺陷；真正的风险是**锁内执行外部 I/O**、**跨锁调用会异步回调的 API**、以及**完全无锁的解锁记录 map**。

### 5.2 死锁/阻塞风险

- `NewSubscriber:242` 持双锁 `pc.Close()`：Pion 回调在 goroutine 中执行，当前不会立即死锁；但回调随后要 `manager.Lock`，会排在新会话后面，造成"新 Subscriber 刚插入就被旧回调删除"（P1-01）。若 Pion 改为同步回调，则直接死锁。
- `ensureAgent:313`（`Agent.Close` → scrcpy `Stop` → 关闭 socket/可能杀 adb server）与 `:349`（`InitDriver` → 启动 scrcpy、3 次重试、每次 sleep 500ms/1000ms）全程持 `manager.Lock`，会阻塞**所有设备**的 `NewSubscriber`/`Start`/清理；HEAD 下这是明确的 head-of-line blocking（WIP 已用 `CreateMu` 把创建移出全局锁，见附录 B）。
- ADB `poll` 持 `m.mu` 调 `runADB`（无超时）是最容易永久挂死的路径（P1-09）。
- `handleListDevices` 持 `devicesDiscoveredMu.RLock` 调 adb；虽然该锁无人写，但一旦 discovery 重新启用，会与轮询形成长锁竞争。
- `startAgentPipeline`/HEAD 事件循环在 `broadcaster.Lock.RLock` 内调用 `DataChannel.Send`；若 SCTP 发送缓冲满导致阻塞，会挡住清理/新会话（P3 级，建议锁外发送）。

### 5.3 goroutine/Agent 泄漏路径（HEAD）

1. **早期协商失败**：PC 不 Close（P1-02）→ Pion goroutine + UDP 端口永久。
2. **Start 失败**：Subscriber 永久留在 map（P1-03），PC 无 cleanup handler；4 次后设备不可用。
3. **浏览器刷新**：WS 返回后 PC/Agent 继续约 30s；若此期间 `Start` 失败/未注册 cleanup，则永久。
4. **Agent 重建**：HEAD 下 `agent.Close()` 停止 driver，但 driver 不关闭 `controlCh`/`videoCh`（`sdriver/scrcpy` 无 `close`，streamAgent 依赖 `done`）；本层 `for event := range agent.FeedbackEvents()` 的 goroutine 在 HEAD 的 streamAgent 中会永久阻塞。**审计期间工作区已给 streamAgent 加 `done` 并让 Feedback/Video/Audio select 它，此条在 WIP 中已修**；但本层仍必须保证所有 Agent 路径都调用 `Close()`（P1-05 的孤儿 Agent 不满足）。
5. **死代码 WS Manager**：若接线，每个 Agent 的 Feedback goroutine 永不结束，Subscribers 永不删除。
6. **ping goroutine**：正常通过 `pingDone` 退出；若 `WriteControl` 卡住最多 5s，可接受。
7. **ADB 轮询**：`Stop()` 从未调用，进程内永久；本身一个 goroutine 可接受，但配合无超时 adb 会卡死。

### 5.4 "浏览器刷新/断线"的服务端行为（要求项）

| 场景 | HEAD 实际 | 期望 |
|---|---|---|
| 关闭标签/刷新 | WS 关闭；PC 进入 ICE disconnected（~5s）→ failed（~25s）后才 `pc.Close`、删 Subscriber、必要时关 Agent | WS 关闭即触发幂等 teardown；Agent 立即停或短暂宽限 |
| 网络短暂抖动 | PC Disconnected 不处理；若恢复则继续（合理），若失败则 30s 后清理 | 区分瞬时抖动与真正断开；给 UI 状态提示 |
| 快速刷新 5 次 | 前 4 个僵尸占位，第 5 个触发 P1-01 覆盖/误删 | 名额按"活跃"会话计；旧会话及时释放 |
| WS 存活但 PC 未连接 | 1s 轮询无超时；永久占用 handler/PC/名额 | 协商超时 + 关闭 |
| 服务退出 | 无任何关闭 | 关闭 PC/Agent/server，恢复背光 |

---

## 6. 缺失的能力（HEAD）

> 下表是**基线 HEAD 的缺失项**。审计期间 WIP 已在 15:10 前后新增并接线 `/healthz`、`/api/status`、`/api/diagnostics`、状态机与看门狗（见附录 B），但本表仍按 HEAD 记录，WIP 未做完整复核。

| 能力 | 现状 | 影响 | 建议契约 |
|---|---|---|---|
| `/healthz` 存活/就绪 | 无 | fnOS/容器/APK 只能看 PID，无法区分"进程活着但 HTTP/编码器坏了" | 无鉴权；返回 `{status, state, version, uptime, time}`；区分 liveness/readiness |
| `/api/status` | 无 | 控制台无法显示服务状态、设备/会话/Agent 计数、最近错误 | 需鉴权；统一状态机 + 组件健康 + 计数 + 版本/模式 |
| `/api/diagnostics` | 无 | 排障只能看 `log.Printf`；无法判断是网络、编码器还是 Agent | 需鉴权；goroutine/heap、每会话 RTT/丢包/帧率、每 Agent 帧计数/最后错误、脱敏配置 |
| 统一状态机 | 无 | Android `Status`、PC `ConnectionState`、Agent `Alive`、`Streaming` 四处各自为政；UI 无法表达"启动中/降级/恢复中" | 服务级 `STOPPED/STARTING/RUNNING/DEGRADED/RECOVERING/STOPPING/ERROR` + 设备/会话/Agent 子状态 + 时间/原因 |
| 看门狗/自动恢复 | 无 | Agent 死亡后已连接观众永久冻屏；只能靠新观众触发重建 | 周期检查帧计数/`Alive`；先 PLI，再重建；指数退避 + 上限 + 冷却；恢复事件入状态机 |
| 重连/ICE restart/trickle/TURN | 无 | NAT 复杂环境失败；页面刷新必须重新握手；无 TURN 时对称 NAT 不可用 | 支持 trickle ICE、ICE restart、可配置 STUN/TURN 列表；会话级重连 token |
| 会话停止/空闲超时 | 无 | 僵尸会话占名额；无法从 UI 踢人 | `POST /api/session/stop`；协商超时；空闲超时；最后观众离开即停 Agent |
| 指标/结构化日志/审计 | 无 | 无 metrics、无 request id、无登录/背光审计；日志噪声大 | Prometheus/expvar；JSON 日志；审计事件（登录、黑屏、设备操作） |
| 优雅停机 | 无 | SIGTERM 不走 Close；背光可能不恢复；资源靠 OS 回收 | 监听 SIGTERM/SIGINT；`http.Server.Shutdown(ctx)`；关闭 PC/Agent/Manager.Stop；恢复背光 |
| 认证硬化 | 部分 | 无 PIN 修改/登出/吊销/全局限流/恒定时间比较/TLS | 设置页改 PIN、logout、token 版本、限流与退避、`Secure` 可配、反代 TLS 文档 |
| ADB 超时/并发控制 | 无 | 单台坏设备拖垮整个管理面 | 所有 adb 命令带 context timeout；锁外采集；轮询间隔/超时可配 |
| 配置化 | 无 | STUN、UDP 范围、最大观众数、轮询间隔、超时全部硬编码 | flag/env/配置文件 + `/api/diagnostics` 脱敏回显 |
| 持久化健壮性 | 部分 | 非原子写、损坏即丢、无备份/迁移 | temp+rename、`.bak`、schema version、文件锁 |
| 测试 | 无 | 生命周期/锁/清理无回归保护 | 至少：并发 unlock、MAX_CLIENTS 边界、刷新清理、Agent 重建、codec 切换、adb 超时 |

---

## 7. 代码重复与死代码

### 7.1 重复

1. **两套会话管理器**：`webSocketManager.go` 与 `webRTCManager.go` 的 `NewSubscriber/Start/ensureAgent/GetAgent/GetSubscriber` 几乎是复制关系（`webSocketManager.go:37-139` vs `webRTCManager.go:118-399`）。前者已被 WebRTC 取代但未删除，且带有同样的 receiptNo 取模 bug。
2. **三套 Android 设备解析**：
   - `android/adbmanager.go:220-255` `ParseDevicesOutput`；
   - `android/connect.go:50-98` `GetDevices` 的回退解析；
   - `android/adbmanager.go:689-725` `legacyDevices` 的字段映射。
   三处的 transport 判定、状态映射、`usb:` 前缀处理并不完全一致，后续很容易出现"列表页和连接页看到不同设备"。
3. **H.264 profile 注册**：`batchRegisterCodecH264` 4 段结构相同，仅 `SDPFmtpLine`/PayloadType 不同（`:463-534`）；H.265 2 段（`:540-575`）。建议表驱动。
4. **设备映射**：`apiDevices.go:20-45` Android/Linux 两段字段拷贝重复。
5. **codec 相关的 MIME/PT 常量**：`PAYLOAD_TYPE_*`、`MimeType` 分支与 scrcpy/linux 驱动配置分散在多个包。
6. **错误 JSON**：`handleScreenWS` 多处 `map[string]any{"status":"error",...}` 重复，无统一错误码。

### 7.2 死代码清单

| 文件 | 行 | 内容 | 判定 |
|---|---|---|---|
| `webservice/webSocketManager.go` | 1-189 | 整个文件（`WSSubscriber`、`WSDeviceBroadcaster`、`WebSocketManager`） | 无构造/调用；死代码 |
| `webservice/deviceDiscovery.go` | 1-27 | 整个文件被注释 | 死代码 |
| `webservice/webmaster.go` | 21-24、41、105-108、135-137、151-154 | `WSConns`/`ScreenSessions`/路由/发现/Close 注释 | 死注释 |
| `webservice/apiDevices.go` | 54-64 | `handleListDevicesDiscoveried` | 路由已注释 |
| `webservice/webRTCManager.go` | 99-114 | 30s 状态打印 goroutine | 死注释 |
| 同上 | 135-140 | playout-delay header 注册 | 死注释 |
| 同上 | 755-762 | 音频 RTCP 处理 | 死注释 |
| 同上 | 766-769 | `STUN_SERVER` | 未使用常量 |
| 同上 | 41、50 | `dataChannelReady`、`PayloadType` | 未使用字段/注释 |
| `webservice/handleScreen.go` | 79-81、184-192 | hash、`removeScreenSession` | 死注释 |
| `webservice/handleUnlock.go` | 74-83 | `handleSetPIN` | 死注释 |
| `webservice/android/connect.go` | 12-21 | `ExecADB` | 无调用，与 sdriver 重复 |
| `webservice/android/discovery.go` | 12-51 | `FindAndroidDevices` | 无调用；`zeroconf` 依赖可删 |
| `utils/bufferdReadWriteCloser.go` | 1-30 | 整个类型 | 无调用 |
| `webservice/device.go` | 3-9 | `Device` 接口 | 仅死 map 使用 |
| `webservice/linux/connect.go` | 5-17 | 受 `HideLocalDesktop` 控制 | 半死；默认不返回 |

> 注：`utils/convert.go` 的 `ParseBitrate` 虽在本层无调用，但被 `sdriver/scrcpy` 使用，**不是死代码**。

---

## 8. 修复优先级建议（不改代码，仅排序）

1. **先堵 P0**：解锁记录加锁/TTL；默认 PIN 强制或首次随机；`CheckOrigin` 白名单；WS 一次性 ticket。
2. **会话生命周期统一收口**：提供幂等 `RemoveSubscriber(deviceID, receiptNo)`；`handleScreenWS` 全程 `defer` 调用；协商阶段超时；Start 失败也清理；处理 Disconnected（宽限）。
3. **MAX_CLIENTS 改为"拒绝"而非"覆盖"**：达上限返回明确错误；receiptNo 单调/不复用；清理时校验 Subscriber 身份。
4. **Agent 生命周期**：per-device `CreateMu`（WIP 已有）+ 与清理共用；重新拿锁后校验 broadcaster 仍在 map；所有 Agent 路径都 `Close()`；PLI/控制回调动态解析当前 Agent。
5. **ADB 健壮性**：所有 adb 命令 context timeout；锁外采集；Wi-Fi 自动重连或删除虚假注释；持久化原子写。
6. **可观测性**：`/healthz`、`/api/status`、`/api/diagnostics`、统一状态机、Agent 帧计数与看门狗（WIP 正在做）。
7. **认证硬化**：随机持久 JWT 密钥（WIP 已有）、吊销、全局限流、恒定时间比较、PIN 不落日志、TLS 文档。
8. **清理**：删除 `webSocketManager.go`/`deviceDiscovery.go`/死注释/未用依赖；合并 Android 解析与 codec 注册；补测试。

---

## 附录 A：审计方法/验证命令

```bash
# 基线
git rev-parse HEAD            # fd319d3...
git status --short

# 行号复核（示例）
git show HEAD:webservice/webRTCManager.go | nl -ba | sed -n '118,258p'
git show HEAD:webservice/android/adbmanager.go | nl -ba | sed -n '276,367p'

# 静态检查（审计时无输出）
GOFLAGS=-mod=mod go vet ./webservice/... ./utils/...

# 依赖语义核对
# pion/webrtc/v4@v4.2.22 peerconnection.go:548-553  -> go handler(cs)
# pion/ice/v4@v4.4.5 agent_config.go:24/31           -> 5s/25s
# gin@v1.12.0 gin.go:214-225, context.go:975-1020    -> 默认信任所有代理
```

未修改任何仓库代码；报告写入过程只新增本 Markdown 文件。

---

## 附录 B：审计期间工作区 WIP（快照，非本报告基线）

> 审计开始时工作区干净（`git status` 仅显示仓库本身），审计过程中出现另一路并发编辑。以下为**观察记录**，未做完整审计/验证；它不改变第 4 节的 HEAD 结论，但可帮助判断哪些问题正在被修复、哪些仍有残余。

快照时间：2026-11-03 15:10（Asia/Shanghai）左右。**WIP 变化很快，以下仅为抽样观察，以最终代码为准。**

```text
 M main.go
 M streamAgent/agent.go
 M streamAgent/eventFeedback.go
 M streamAgent/streaming.go
 M webservice/handleScreen.go
 M webservice/handleUnlock.go
 M webservice/jwt.go
 M webservice/webRTCManager.go
 M webservice/webmaster.go
?? utils/logfile.go
?? webservice/apiDeviceOps.go
?? webservice/apiFiles.go
?? webservice/apiSystem.go
?? webservice/bootstrap.go
?? webservice/health.go
?? webservice/session.go
?? webservice/supervisor.go
```

| HEAD 问题 | WIP 观察 | 残余风险 |
|---|---|---|
| P0-01 解锁 map 并发 fatal | 已加 `unlockMu`、`pruneUnlockRecordsLocked`、`pinMatches` 恒定时间比较 | 读记录/校验 PIN/写回不是同一临界区：并发失败请求会互相覆盖 `Attempts`（丢失更新），可在窗口内放大尝试次数；`ClientIP()` 仍默认信任 XFF，未 `SetTrustedProxies` |
| P0-02 默认无认证 + Origin 全放行 | `LoadOrCreatePIN` 首次生成随机 PIN（空 PIN 仅 `-no-auth`）；`CheckOrigin` 改为 `allowedOrigin`（同 Host，默认拒绝跨站；可用 `webscreen_allow_any_origin` 放开） | `allowedOrigin` 对空 `Origin` 放行（non-browser 客户端）；未做设备归属校验，有 PIN 仍可控制所有已连设备；`webscreen_allow_any_origin` 是回退风险 |
| P1-01 MAX_CLIENTS 取模覆盖 | `NewSubscriber` 已改为 `len(Subscribers) >= 4` 拒绝 + 找空位 | 清理仍只按 `receiptNo` 删除，不校验 Subscriber 身份；Broadcaster 删除重建、receiptNo 从 0 重新开始时，旧 PC 的异步 Closed 回调仍可能误删新会话 |
| P1-02 早退 PC 泄漏 | `NewSubscriber` 已加 `negotiated` + defer `pc.Close()` | `AddTrack(nil)` 的 panic 风险仍在 |
| P1-03 / P1-04 会话不清理 | `handleScreenWS` 新增 `release` defer，WS 关闭时 `RemoveSubscriber`；`RemoveSubscriber` 在最后一人离开时关 Agent/PC | `RemoveSubscriber` 只在 `remaining==0` 时 `sub.PeerConnection.Close()`；多观众时 WS 关闭只删 map、不关 PC，仍要等 ICE Failed 才回收；所谓"bounded timeout"注释存在，但循环里只有 `c.Request.Context()` 与 200ms sleep，没有实际 deadline |
| P1-06 Agent 死亡无检测 | 新增 `supervisor.go`：2s tick，视频停滞 6s → 先 PLI、再重建、退避/冷却；`session.go` 提供每设备/每会话快照；PLI 改为动态取当前 Agent | `Start` 仍把 `agent.HandleEvent` 捕获为旧指针（数据通道控制），重建后触控/键盘仍可能失效；`ensureAgent` 重建与 `RemoveSubscriber` 的竞态需复核 |
| P1-11 编解码切换冻住旧观众 | 15:10 快照的 `NewSubscriber` 仍是同一套 `CodecKey` 替换 Track 的逻辑 | 仍存在；混合 Chrome/Safari 会互相冻屏 |
| P1-09 ADB 锁内无超时 | 未见 `adbmanager.go` 修改 | 仍存在；`SetTrustedProxies` 也未见 |
| P1-05 孤儿 Agent | `ensureAgent` 改为 per-device `CreateMu`，创建移出全局锁（改善 head-of-line） | `RemoveSubscriber` 不拿 `CreateMu`；`ensureAgent` 拿到 `broadcasterFor` 后长时间初始化，期间 Broadcaster 仍可能被删，之后启动 Agent → 孤儿风险仍在 |
| streamAgent goroutine 泄漏 | `Agent` 增加 `done`/`sync.Once`/`Close`，Feedback/Video/Audio 循环 select `done` | 本层所有 Agent 都必须 `Close()`（孤儿路径不满足）；`Agent.Start` 失败仍无上报 |
| 缺失 /healthz、/api/status、/api/diagnostics、状态机、看门狗 | `health.go`（状态/组件/错误环/转换）、`apiSystem.go`（Status/Diagnostics 结构 + handler）、`supervisor.go`、`session.go` 已新增；`webmaster.go` 已注册 `/healthz`、`/api/status`、`/api/diagnostics` 并 `supervisor.start()`；`Close()` 已有 `Shutdown` + `supervisor.stop` + `WebRTCManager.CloseAll` + `Manager.Stop`；`main.go` 已监听 SIGTERM | 未做完整审计；`health.go` 的 `setState` 把未格式化的 `reason` 存入 `StateTransition.Reason`（与 `stateMsg` 不一致）属小瑕疵；其余新文件（`apiDeviceOps.go`、`apiFiles.go`、`bootstrap.go`、`utils/logfile.go`）未审 |

**给后续工作的提示**：如果这份报告用于验收，请以最终提交为准重新跑一次行号核对；本报告主结论针对 HEAD，WIP 已修项已在表中标注，避免重复修/误判。

---

## 附录 C：最严重问题速查（给摘要用）

| 排名 | 级别 | 位置 | 问题 |
|---|---|---|---|
| 1 | P0 | `webservice/handleUnlock.go:27`（及 37/43/54/60/71） | 解锁记录 map 无锁并发读写 → 进程 fatal |
| 2 | P0 | `main.go:38-40` + `webservice/webmaster.go:84-87` + `webservice/handleScreen.go:26-30` | 默认空 PIN + Origin 全放行 → 任意网页接管设备 |
| 3 | P1 | `webservice/webRTCManager.go:237-253`（清理 `:697-723`） | receiptNo 取模覆盖 + 异步回调误删新会话 |
| 4 | P1 | `webservice/webRTCManager.go:201-231`、`:287`；`handleScreen.go:117-122`、`:172-181` | 失败/断开路径不清理 PC/Subscriber，刷新后 Agent 空转、名额泄漏 |
| 5 | P1 | `webservice/android/adbmanager.go:289-303`、`:433-455`、`:257-268` | 持 ADB 全局锁执行无超时 adb 命令 → 一台坏设备拖垮整个管理面 |
