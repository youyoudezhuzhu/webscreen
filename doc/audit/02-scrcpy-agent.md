# WebScreen 代码审计报告 02：scrcpy 驱动、StreamAgent 与 Linux Recorder

| 项目 | 内容 |
|---|---|
| 审计对象 | `sdriver/`（`comm/`、`scrcpy/`、`dummy/`、`linux/`、`sunshine/`、接口/事件/类型）、`streamAgent/`、`utils/adb.go`、`utils/localroot.go`、`utils/features.go`、`linuxRecorder/` |
| 仓库 HEAD | `fd319d3 fix(1.2.15): 修复上一提交中版本文件被清空的问题` |
| 工作树快照 | 2026-11-03T15:06+08:00。**注意：审计期间工作树正被并发修改**（`streamAgent/agent.go`、`streaming.go`、`eventFeedback.go`、`webservice/*`）。本报告对这三个 streamAgent 文件采用 15:06 快照：`agent.go sha256 5c834abf…`、`streaming.go f90acf37…`、`eventFeedback.go f0eebc8d…`；`sdriver/`、`linuxRecorder/`、`utils/` 与 HEAD 一致。若后续行号漂移，以正文引用的代码片段为准。 |
| 审计方式 | **纯静态只读**。未修改任何业务代码。为核对 scrcpy 5.0.1 线上协议，使用 `androguard 4.1.4` 反编译了内嵌 jar（`sdriver/scrcpy/bin/scrcpy-server-v5.0.1` 的 `classes.dex`，类 `Streamer`、`DesktopConnection`、`ControlMessageReader`、`DeviceMessageWriter`、`Controller`）；同时核对 `github.com/pion/rtp v1.10.5` 本地源码。 |
| 编译环境 | Go 1.27.3（`/usr/local/go/bin/go`）。未进行真机运行时验证，运行期结论均标注推导依据。 |
| 严重度定义 | **P0** 默认路径即可导致整个服务/全部设备不可用、进程崩溃，且无自愈；**P1** 主要功能失效、可远程触发故障、安全暴露或需重启才能恢复；**P2** 特定条件失效、竞态/资源泄漏、可观测性缺陷；**P3** 体验、冗余、死代码、一致性问题。 |

---

## 0. 结论摘要

1. **协议层实现总体是对的，但只对"正常流"正确**。`Streamer.writeFrameMeta` 的三个标志位（session `1<<63`、config `1<<62`、keyframe `1<<61`）与 `readScrcpyFrameHeader` 完全匹配；本机模式的 `tunnel_forward=true` + `send_dummy_byte=false` 也是正确的——反编译确认 `tunnel_forward` 分支会在每条 socket 上额外写 1 个 dummy 字节，而反方向（adb reverse）不会。这部分**没有**"抄错协议"的问题。
2. **控制通道的设备消息解析是硬伤**：`transferControlMsg` 把所有消息都当 `[type 1][length 4]`。scrcpy 5.0.1 的 `ACK_CLIPBOARD` 是 `[type 1][sequence 8]`、`UHID_OUTPUT` 是 `[type 1][id 2][size 2][data]`。只要这些消息被服务端刷新进流（写入带非 0 sequence 的剪贴板后、或使用 UHID 时），驱动器就会把 sequence/id/size 当成长度并 `io.CopyN` 消费后续字节，控制通道读循环从此假死（不报错、不 markDead）。
3. **`Close()` 不保证停掉 scrcpy 子进程，也不保证回收全部 goroutine**：本机模式只 `Kill` 了 `sh -c` 包装进程（没有进程组、没有 wait、没有 pkill）；adb 模式只删 reverse 映射 + cancel ctx，远端 `app_process` 可能继续存活。`VideoChan/AudioChan` 永远不会被关闭，生产者一旦阻塞在 `chan <-` 上，关连接也救不回来。
4. **无读超时、无帧监测、`Alive()` 只看 EOF**：编码器卡死、USB/编码器 hang、socket 半开时，视频 Goroutine 永远阻塞，`Alive()` 仍为 true，不会重建。P0 级"永久黑屏且无自愈"。
5. **多设备并发不可用**：`scid` 恒为 `"00000000"`，host 模式监听端口恒为 `27183`。第二台 Android 设备启动会话必然 `bind: address already in use`；即使端口复用，两台设备的流也会争抢同一个 listener。
6. **控制事件的长度校验存在一个进程级崩溃入口**：`parseGetClipboardEvent` 只依赖 `parseEvent` 的 `len(raw) >= 1`，随后直接读 `raw[1]`；该回调运行在 Pion DataChannel 的读 goroutine 中且无 recover，一个 1 字节的 `0x08` 消息即可让服务进程退出（P0-1）。另外 `InitDriver` 对 nil `DriverConfig`/sunshine nil driver 不设防（P1-13）。
7. **AV 同步名不副实**：视频在 `UseLocalTimestamp=false` 时用设备 PTS，音频永远用 `time.Since(startTime)`，两者时间原点不同；`AVSync` 在 Agent 内只被打印，实际仅影响 track 的 streamID。开启"本地时间戳"时两者都用本地时钟，但视频用的是"消费时刻"而非采集时刻。
8. **音频通道没有独立恢复能力**：payload 读错误被 `_` 丢弃、OpusHead 配置包被当作样本送进 Opus payloader、音频 EOF 直接 `markDead` 杀掉整个会话；设备不支持 Opus 时不是回退 AAC，而是直接关音频。
9. **缺失能力**（详见 §4）：首帧等待、无帧看门狗、音频独立恢复、Agent 重建退避、读写 deadline、PLI 节流、ACK/UHID_OUTPUT 处理、多设备端口/SCID 分配、旋转通知、AVSync 真实现。
10. **大量死代码/重复代码**：`structs.go` 整个文件、`sdriver/linux` 远程分支、`ssh.go`、`dummy`、`sunshine`、`GenerateSCID`、`ShowDeviceInfo`/`ShowFrameHeaderInfo`、`AndroidKeyCodeToX11`、v4.0/v4.1 两个未使用的 jar 等；同一套 NAL 类型判断/起始码/按键映射至少复制 3 份且已出现不一致。

### 严重度统计

| 级别 | 数量 | 主要分布 |
|---|---|---|
| P0 | 2 | 畸形控制事件 panic；无读超时/无帧监测 |
| P1 | 13 | 控制 ACK 失步、Close 收尾、多设备端口、启动握手、LinearBuffer、AV 时钟、UHID 误报、InitDriver 阻塞、音频通道、控制错误吞掉、Recorder 安全/误删、nil 配置/nil driver |
| P2 | 21 | 见 §3.3 |
| P3 | 26 | 见 §3.4（含死代码/重复） |

---

## 1. scrcpy 协议实现说明

### 1.1 三条连接与两种传输模式

scrcpy 协议不是单连接多路复用，而是**三条独立 socket**：video、audio、control。服务端在 `DesktopConnection.open(scid, tunnelForward, control, video, audio, sendDummyByte)` 中按 **video → audio → control** 的顺序建立（开启的流才建立），随后才发送设备元信息。本项目的 `New()` 也严格按这个顺序 `Accept`（`sdriver/scrcpy/driver.go:417-457`）：

```go
if options["video"] == "true" {
    conn, err := listener.Accept()
    ...
    err = da.readDeviceMeta(conn)   // 64 字节设备名，只在第一条(video) socket 上
    ...
    da.assignConn(conn)             // 读 4 字节 codec id = "h264"/"h265"/"av1"
}
if options["audio"] == "true" {
    conn, err := listener.Accept()
    da.assignConn(conn)             // 读 4 字节 codec id = "opus"/"aac "
}
if options["control"] == "true" {
    conn, err := listener.Accept()
    da.controlConn = conn           // 控制 socket 没有 header
}
```

#### host 模式（PC + adb，`localMode == false`）

- 本地 `net.Listen("tcp", ":27183")`（`driver.go:170`）；
- `adb reverse localabstract:scrcpy_<scid> tcp:27183`（`driver.go:134-141`）；
- `adb push` jar 到 `/data/local/tmp/scrcpy-server`，再 `adb shell 'CLASSPATH=... app_process / com.genymobile.scrcpy.Server 5.0.1 ...'`（`adb.go:66-84`、`adbutils.go:75-82`）；
- 服务端以 **client** 身份连 `localabstract:scrcpy_<scid>`，adbd 把它转发到主机 `tcp:27183`；服务端在 `tunnel_forward=false` 分支**不会**写 dummy 字节（已从 dex 的 `DesktopConnection.open` 反编译确认），所以 Go 端直接读 64 字节名字 + 4 字节 codec id 是正确的。

#### 本机 root 模式（`-local-root`，`localMode == true`）

- 不再 push、不再 reverse：把内嵌 jar 写到 `/data/local/tmp/webscreen/scrcpy-server`（`local.go:61-69`）；
- 启动参数显式加 `tunnel_forward=true`、`send_dummy_byte=false`（`driver.go:387-394`）；
- 服务端自己 `new LocalServerSocket("scrcpy_<scid>")`（Android abstract unix socket），并在**同一次 open 中先把 3 条连接全部 accept**，之后才发送 device meta；
- 因此客户端不能"accept 一条读一条"：那样会在 `readDeviceMeta` 上死锁。`abstractListener.connectAll()` 一次性把 `count` 条 unix 连接全部 dial 好再交由 `Accept` 分发（`local.go:118-142`），这个设计是对的。
- 细节：`tunnel_forward` 分支中，服务端会在**每条** accept 到的 socket 上写 1 个 dummy 字节（video/audio/control 各一次，`sendDummyByte=true` 时）。本项目把它关掉，保持与 adb 模式一致的流格式；反编译 `DesktopConnection.open` 已确认这三处 `write(0)` 只存在于 tunnelForward 分支。若以后误删 `send_dummy_byte=false`，三条流会整体错位 1 字节。

**连接分类与坑**：`assignConn` 用 4 字节 codec id 判别流（`driver.go:507-525`），但错误路径不返回错误、不关闭 conn；`readCodecID` 读失败只返回 `""`（`driver.go:588-597`）。如果 codec id 读失败/不识别，video/audio conn 会被静默丢弃，`New()` 仍返回成功，最终表现为"连接成功但永远无画面"，且没有任何错误消息。

### 1.2 帧头与帧格式

每条视频/音频流由若干 packet 组成，packet header 固定 12 字节，大端：

| 偏移 | 长度 | 含义 |
|---|---|---|
| 0 | 8 | `pts_and_flags`：bit63=session，bit62=config，bit61=keyframe，低 61 位=PTS（微秒） |
| 8 | 4 | payload 长度 |

反编译 `Streamer.writeFrameMeta` 得到的常量：config 为 `0x4000000000000000`（`1<<62`），keyframe 为 `0x2000000000000000`（`1<<61`）；`writeSessionMeta` 写入 `0x80000000`（视频带 1 个标志位时是 `0x80000001`），随后 4 字节 width、4 字节 height。Go 端解析（`driver.go:570-586`）：

```go
ptsAndFlags := binary.BigEndian.Uint64(headerBuf[0:8])
packetSize := binary.BigEndian.Uint32(headerBuf[8:12])
isConfig := (headerBuf[0] & 0x40) != 0   // bit62
isKeyFrame := (headerBuf[0] & 0x20) != 0 // bit61
pts := ptsAndFlags & 0x1FFFFFFFFFFFFFFF  // 低 61 位
```

结论：**标志位/掩码与 5.0.1 服务端一致**。视频 session packet 由 `convertVideoFrame` 在 `headerBuf[0]&0x80 != 0` 时读取 `[4:8]`/`[8:12]` 作为宽高（`transferFrame.go:26-33`），也与 `writeSessionMeta` 的布局一致。

数据面的约定：

- video/audio 的第一条 socket 在 `send_stream_meta=true`（默认）时先发 4 字节 codec id；视频 socket 还先有 64 字节 device name（`DesktopConnection.sendDeviceMeta` 固定 64 字节、UTF-8 截断到 63 字节 + 0 填充）。驱动读取顺序与之一致。
- video payload 是 Annex-B 编码数据；本驱动**硬假设每条 NAL 以 4 字节 `00 00 00 01` 开头**（`transferFrame.go:63`、`cache.go:9`、`pruneVideoFrame.go:24`、`linux/driver.go:157-166`）。`payloadBuf[4]` 直接取 NAL header，这对 3 字节起始码的流会错位。
- audio payload 是 Opus packet。Opus 的 codec config（`OpusHead`，以 `AOPUSHDR` 开头、后跟 8 字节长度）也会作为 **config packet** 出现在音频流里（反编译 `Streamer.fixOpusConfigPacket` 证实），带 `1<<62` 标志。驱动没有处理这个标志。
- 视频 config packet 的 payload 通常是 `SPS(+PPS)` 或 `VPS+SPS+PPS`，驱动不直接转发，而是异步 `go da.updateCache(...)` 缓存，并在下一个 IDR 前拼接（`transferFrame.go:83-99`、`cache.go:105-132`）。
- 本仓库没有 `media.Sample` 类型，对应的样本结构是 `sdriver.AVBox`（`sdriver/types.go:15-19`），字段为 `Data []byte`、`PTS uint64`、`NoDuration bool`。下文所有 PTS/样本讨论均指它。

### 1.3 控制消息编码

控制 socket 由客户端写、服务端 `ControlMessageReader` 读；服务端还会回写 `DeviceMessage`。下表按服务端反编译结果核对客户端实现（`sdriver/scrcpy/control.go`）：

| 消息 | type | 服务端布局 | 本项目实现 | 结论 |
|---|---|---|---|---|
| INJECT_KEYCODE | 0 | action 1 + keycode 4 + repeat 4 + meta 4（共 14） | `control.go:41-58` 14 字节 | ✅ 匹配 |
| INJECT_TEXT | 1 | 长度前缀 UTF-8 | 未实现 | ❌ 缺能力 |
| INJECT_TOUCH_EVENT | 2 | action 1 + pointerId 8 + position(x4,y4,w2,h2) + pressure 2 + buttons 4 + actionButton 4（共 32） | `control.go:9-39` 32 字节 | ⚠️ 长度对；`actionButton` 又写了一次 `Buttons`（见 P2） |
| INJECT_SCROLL_EVENT | 3 | position 12 + hscroll 2 + vscroll 2 + buttons 4（共 21） | `control.go:79-107` 21 字节 | ✅ 匹配 |
| BACK_OR_SCREEN_ON | 4 | action 1 | 未实现 | ❌ |
| EXPAND_NOTIFICATION/SETTINGS/COLLAPSE | 5/6/7 | 空 | 未实现 | ❌ |
| GET_CLIPBOARD | 8 | copyKey 1 | `control.go:142-158` 2 字节 | ✅ |
| SET_CLIPBOARD | 9 | sequence 8 + paste 1 + 长度 4 + UTF-8 | `control.go:109-140` | ✅ 编码；ACK 未处理（P1） |
| SET_DISPLAY_POWER | 10 | bool 1 | 未实现 | ❌ |
| ROTATE_DEVICE | 11 | 空 | `control.go:66-77` | ✅ |
| UHID_CREATE | 12 | id 2 + vendor 2 + product 2 + name(1 字节长度) + desc(2 字节长度) | `control.go:160-213` | ✅ 布局；name 长度截断风险 |
| UHID_INPUT | 13 | id 2 + 长度 2 + data | `control.go:215-241` | ✅；Size 与 Data 不校验 |
| UHID_DESTROY | 14 | id 2 | `control.go:243-259` | ✅ |
| OPEN_HARD_KEYBOARD_SETTINGS | 15 | 空 | 未实现 | ❌ |
| START_APP | 16 | 字符串 | 未实现 | ❌ |
| RESET_VIDEO | 17 | 空 | `control.go:261-274`（`TYPE_REQUEST_IDR` 别名） | ✅ 可发送；但语义是"重置采集"，很重 |

**设备 → 客户端**的消息（`DeviceMessageWriter` 反编译）：

| 消息 | type | 布局 | 本驱动 |
|---|---|---|---|
| CLIPBOARD | 0 | 长度 4 + UTF-8 | ✅ `transferFrame.go:156-165` |
| ACK_CLIPBOARD | 1 | sequence 8（**无 length 字段**） | ❌ 当成长度读，直接把控制流读崩 |
| UHID_OUTPUT | 2 | id 2 + size 2 + data | ❌ 当成长度读，直接读崩；且不向上层反馈 |

### 1.4 UHID 注入

- UHID 设备的创建/输入/销毁走控制消息 12/13/14，编码与服务端一致（见上表）。
- 设备侧真正打开 `/dev/uhid` 是在服务端 `UhidManager.open`；本机模式中服务端 `dropRootPrivileges()` 会 `setuid(2000)`，但保留启动者的补充组。本项目通过 `SysProcAttr.Credential{Groups: ...}` 把 `uhid` 组（读 `/dev/uhid` 的 gid，回退 `AID_UHID=3011`）带进子进程（`local_groups_unix.go:31-55`、`local.go:195-199`）。这是本 fork 针对真机 UHID EACCES 的关键修复，逻辑成立。
- 但 `Capabilities().CanUHID` 在拿到 control 连接后无条件置 true（`driver.go:452-455`），并没有探测 `/dev/uhid` 是否可 open；host 模式也没有加组。设备不支持/无权限时，点击 UHID 会让服务端 Controller 线程抛异常并退出（仓库 `doc/android-apk.md:97-118` 记录的真实故障），而 UI 仍然显示"支持"。
- 设备回写的 `UHID_OUTPUT`（键盘 LED、手柄 rumble 等）完全未处理；`transferControlMsg` 还会因帧格式错误卡死。

### 1.5 app_process 启动参数（本机模式）

`local.go:155-217` 构造的命令等价于：

```sh
CLASSPATH=/data/local/tmp/webscreen/scrcpy-server \
ANDROID_ROOT=/system ANDROID_DATA=/data TMPDIR=/data/local/tmp/webscreen \
/system/bin/app_process64 / com.genymobile.scrcpy.Server 5.0.1 \
  scid=00000000 max_size=3840 max_fps=120 video=true video_bit_rate=4000000 \
  video_codec=h264 video_codec_options=... audio=true control=true \
  cleanup=true log_level=info video_encoder=... tunnel_forward=true send_dummy_byte=false
```

要点：

- `argv` 由 `toScrcpyArgv` 生成：`"/"` 是 app_process 的 `cmd-dir`，第二个参数是主类，第三个是版本，之后是 `key=value`（`local.go:155-159`）。版本必须与 jar 内 `BuildConfig.VERSION_NAME` 完全一致（`config.go:10-21` 的注释已说明）。
- 参数值先经 `shellQuote`（单引号 + `'\''` 转义），再整体交给 `/system/bin/sh -c`，避免注入；但 `LocalWorkDir` 等常量是硬编码，`resolution` 直接来自浏览器配置——`new_display` 的 resolution 未做校验，会原样进入 shell 引号内（有引号保护，不构成命令注入，但可造成 scrcpy 参数解析失败）。
- `cmd.Dir = /data/local/tmp/webscreen`，stdout/stderr 直接继承 webscreen 的 stdout；`cleanup=true` 会让服务端启动时 unlink 自身 jar。
- root 时设置 `Credential{Uid:0,Gid:0,Groups:[0,<uhid gid>]}`；服务端随后自己 `setuid(2000)`，保留组。
- `app_process64` 不存在时回退 `/system/bin/app_process`（`local.go:162-167`），不校验 ABI/可执行位。
- `stopLocalServer` 只 `Process.Kill()` 这个 `sh`，没有 `Setpgid`、没有 `wait`、没有 `pkill`；如果 `sh` 没有 exec 优化，`app_process` 会成为孤儿。

### 1.6 关键帧请求（PLI / IDR）路径

- 浏览器侧有两条触发：RTCP PLI（`ListenRTPVideo`）和 signaling WebSocket 的 `0x63` 消息；两者最终调用 `Agent.PLIRequest()` → `driver.RequestIDR(false)`。
- `RequestIDR`（`interface.go:65-84`）的逻辑：

```go
if len(LastSPS)==0 && len(LastPPS)==0 && len(LastVPS)==0 && len(LastIDR)==0 {
    sd.KeyFrameRequest(); return
}
if firstFrame {
    sd.sendCachedKeyFrame(); sd.KeyFrameRequest(); return
} else if time.Since(sd.LastIDRRequestTime) < 2*time.Second {
    sd.sendCachedKeyFrame(); return
}
sd.KeyFrameRequest()
// sd.LastIDRRequestTime = time.Now()   ← 被注释掉
```

- **节流分支永远不会命中**：`LastIDRRequestTime` 在任何地方都没有被赋值，`time.Since(zero)` 是巨大值。因此每次 PLI 都发送 `TYPE_RESET_VIDEO`；缓存关键帧（`sendCachedKeyFrame`）实际上几乎走不到（除非 `firstFrame && 已有缓存`）。
- `KeyFrameRequest` 发送的 type 17 在 5.0.1 中由 `Controller.resetVideo()` 处理，内部是 `surfaceCapture.getCaptureControl().reset(4)`（反编译确认），即 **重置视频采集/编码器**，不是轻量 PLI。每次浏览器丢包都重置编码器，会带来黑帧/码率尖峰/额外延迟。
- 若 `control=false`，`controlConn == nil`，`KeyFrameRequest` 直接 return nil，没有任何替代路径请求 IDR；只能等自然 GOP。
- 缓存关键帧路径本身也不安全：`sendCachedKeyFrame` 在 PLI 调用方 goroutine 里直接 `da.VideoChan <- ...`，若 channel 满且没有消费者，会永久阻塞 RTCP/信令 goroutine。

### 1.7 编码器切换 / 分辨率切换 / 旋转后的重建路径

- **编码器切换（H.264↔H.265）**：驱动本身没有"切换"逻辑，`New()` 只读取一次 `config["video_codec"]`/`video_encoder` 并拼进 server 参数（`driver.go:353-371`）；切换依赖外层检测 `AgentConfig` 变化 → `Agent.Close()` → 新建 `ScrcpyDriver`（`webRTCManager.go` 的 configKey/CodecKey 机制）。因此切换的可靠性取决于 `Close()` 是否真能清掉旧 server/socket（见 P1-2/P1-4）。
- **分辨率/`new_display` 切换**：同属"重建会话"路径；`resolution`/`max_fps` 变化会进入新的 server 启动参数。注意 `new_display` 的 DPI 参数写错（P2-10），可能导致虚拟显示创建失败。
- **旋转（运行中）**：不重建会话。scrcpy 服务端会依次发送 `session meta`（新宽高）→ codec config（新 SPS/PPS）→ IDR。驱动侧 `convertVideoFrame` 在 session packet 上调用 `updateSize`（`transferFrame.go:27-32`），在 config packet 上 `go updateCache`（异步）；随后 IDR 用缓存 SPS/PPS 拼接。**问题**：`updateCache` 是异步 goroutine，IDR 到达时可能还没缓存好新 SPS，导致"新 IDR + 旧 SPS"（P2-2）；`mediaMeta` 变更没有推送给前端（P2-12），旋转后浏览器输入坐标仍按旧宽高缩放，直到重连。`RotateDevice`（`control.go:66-77`）也只发送旋转命令，注释掉的宽高交换没有执行。
- 结论：**编码器切换**靠外部重建，可用但依赖 Close 收尾；**分辨率切换**同理；**运行中旋转**没有完整重建/通知链路，存在 SPS 竞态与前端坐标滞后。

### 1.8 Linux / Dummy / Sunshine 驱动的有效性判定

- **Linux 驱动（`sdriver/linux`）**：是活代码，`Makefile` 会把 `linuxRecorder` 编译成 `sdriver/linux/bin/recorder` 并由 `//go:embed` 嵌入（`driver.go:17-18`）。但它只在 `DEVICE_TYPE_LINUX`/`"xvfb"` 时可达，而 `utils.HideLocalDesktop()` 默认隐藏"Linux Desktop"条目（fnOS/APK 部署下无桌面）；即使放开，也存在无音频、固定 1920x1080、recorder 不回收、无 `Alive()`、`RequestIDR` 空实现等缺陷（P2-19/20/21）。**远程分支（`PushAndStartRecorder`/`ssh.go`）是死代码**：`d.ip` 被注释，恒为 `""`，`New` 永远走本地分支。
- **Dummy 驱动（`sdriver/dummy`）**：**死代码**。`agent.go:107-114` 整段被注释，`DEVICE_TYPE_DUMMY` 不会进入；驱动本身还有 `Start()` 签名与接口不一致、NAL 无起始码、`Stop` 后不可重启等问题。
- **Sunshine（`sdriver/sunshine`）**：**测试/实验代码**，硬编码 `192.168.0.61`、PIN `1234`，只在 `DEVICE_TYPE_SUNSHINE` 时调用 `SSTest()`；之后 `sa.driver` 仍为 nil，`InitDriver` 末尾 `sa.driver.Capabilities()` 会 panic（P1-13）。设备列表不提供该类型，但 `/ws` 客户端可自行传入 `device_type=sunshine` 触发。
- **Linux recorder（`linuxRecorder`）**：活代码（被 Linux 驱动嵌入执行），wayland/sway、xorg、Xvfb 三后端均有实现；但它是"采集端 + 输入注入端"合一，安全面（P1-11）和误删用户 socket（P1-12）需要优先修。

---

## 2. 功能清单表

状态：✅ 正常；⚠️ 有缺陷；🟡 体验不足；❌ 未实现；💀 死代码/不可达。

| # | 功能 | 状态 | 证据/说明 |
|---|---|---|---|
| 1 | H.264 视频流（Annex-B） | ✅ | `transferFrame.go:12-107`；Pion payloader 正常处理有无起始码的 NAL |
| 2 | H.265 视频流 | ⚠️ | 仅识别 19/20/21 关键帧，16-18（BLA）被 `default: continue` 丢弃；`transferFrame.go:74` |
| 3 | AV1 视频 | ❌/💀 | `assignConn` 接受 `"av1"`（`driver.go:510-514`），但 NAL 解析和 payloader 都不支持，帧被逐条丢弃 |
| 4 | 视频 config（SPS/PPS/VPS）缓存并拼接到 IDR | ⚠️ | `cache.go` 正确拼接，但 `go updateCache` 异步、与 IDR 竞争；空缓存时会拼出连续起始码 |
| 5 | 编码器切换（H264↔H265） | ✅ | 依赖 WebRTC 层 config key 重建；驱动本身不做切换（重启 scrcpy 会话） |
| 6 | 分辨率/旋转切换 | ⚠️ | session packet 更新 `mediaMeta`，SPS 更新宽高；但不通知前端、不主动请求 IDR，且 SPS 缓存异步竞争 |
| 7 | 码率/最大尺寸/帧率参数下发 | ✅ | `driver.go:353-371`；默认 3840/120/4M 与 UI 默认不同（P3） |
| 8 | new_display 虚拟显示 | ⚠️ | `fmt.Sprintf("%s/%d", resolution, max_fps)` 把 fps 当 dpi（`driver.go:380-385`） |
| 9 | Opus 音频 | ⚠️ | 流与 RTP 打通；但 config 包未处理、PTS 被忽略、音频错误会杀会话 |
| 10 | AAC 音频 | ❌/💀 | 能识别 `"aac "` 并挂 audioConn，但 `streamAgent` 永远用 Opus payloader（`streaming.go:117`）；协议层实际不可用 |
| 11 | 设备不支持 Opus 时回退 AAC | ❌ | 直接 `config["audio"]="false"`（`driver.go:151-155`），只发一条 toast |
| 12 | 音频独立恢复 | ❌ | 音频 EOF `markDead` 整个会话（`transferFrame.go:114-117`）；无单独重建 |
| 13 | 触摸注入 | ✅/⚠️ | 32 字节布局正确；但 `actionButton` 复用 Buttons、宽高来自可能为 0 的 mediaMeta |
| 14 | 键盘按键注入 | ✅ | 14 字节正确 |
| 15 | 文本输入（INJECT_TEXT） | ❌ | 无事件类型、无消息实现 |
| 16 | 滚轮注入 | ✅ | 21 字节正确 |
| 17 | 旋转命令 | ✅ | type 11 |
| 18 | 剪贴板读取（GET_CLIPBOARD） | ✅/⚠️ | 发送正确；收到 CLIPBOARD 能解析；ACK 不处理 |
| 19 | 剪贴板写入（SET_CLIPBOARD） | ✅/⚠️ | 编码正确；服务端 ACK 导致控制通道失步（P1） |
| 20 | 剪贴板 ACK / UHID_OUTPUT 反馈 | ❌ | 未处理，且会被当成 header 吃掉 |
| 21 | UHID 鼠标/键盘/触控 | ✅/⚠️ | 编码正确、组已修；但能力误报、无输出通道 |
| 22 | PLI / IDR 请求 | ⚠️ | 路径可达，但节流失效、每次重置采集、无 control 时无退路 |
| 23 | 多客户端观看同一设备 | ✅ | 共享 TrackLocalStaticRTP；音频/视频单 goroutine 扇出 |
| 24 | 多台 Android 设备同时串流（host 模式） | ❌ | 固定端口 27183 + 固定 scid；第二台 `bind` 失败（P1） |
| 25 | 本机 root 模式（abstract socket） | ✅/⚠️ | 主流程可用；accept 超时、closed 竞态、资源泄漏见 P2 |
| 26 | 断流检测/自动重建 | ⚠️ | 只有 EOF 触发 `Alive()=false`；无帧卡死检测不到（P0） |
| 27 | 首帧等待/超时 | ❌ | Start 后立即返回；无首帧计时、无失败提示 |
| 28 | AVSync | ❌/💀 | Agent 只打印 `AVSync`；WebRTC 层只改 streamID；音频视频时钟不同源 |
| 29 | 本地时间戳 | ⚠️ | 只影响视频；音频永远本地时钟；视频用消费时刻 |
| 30 | 读/写 deadline、半开连接检测 | ❌ | 除 listener 外无任何 `SetReadDeadline`/`SetWriteDeadline` |
| 31 | 错误反馈给前端 | ⚠️ | 控制写失败只打日志；`SendEvent` 恒返回 nil；断流有 toast |
| 32 | Linux 桌面驱动（wayland/xorg/xvfb） | ⚠️ | 可用但无音频、无 Alive、Meta 固定 1920x1080、recorder 不回收；默认被 `HideLocalDesktop` 隐藏 |
| 33 | Linux 远程主机（SSH/scp） | 💀 | `cfg["ip"]` 被注释，`d.ip` 恒空；`PushAndStartRecorder` 不可达 |
| 34 | Linux recorder（采集端） | ⚠️ | 三后端可工作；但 0.0.0.0 无认证、误删用户 socket、分辨率解析可 panic |
| 35 | Dummy 文件驱动 | 💀 | `agent.go:107-114` 整段注释；驱动仍编译但不可达 |
| 36 | Sunshine 配对 | 💀 | 硬编码 IP/PIN 的测试代码；`DEVICE_TYPE_SUNSHINE` 分支会 nil 解引用 |
| 37 | H.264/H.265 SPS 解析 | ⚠️ | 能取宽高；H264 未去防竞争码、裁剪按 4:2:0 假设、帧率靠猜 |
| 38 | 帧缓冲 | ⚠️ | 20MB 线性环形；越界 panic、回绕覆盖在途帧 |
| 39 | 诊断统计（帧数/延迟） | 🟡 | 工作树新增 `Stats()` 计数，但无任何消费者/告警逻辑（报告快照内） |
| 40 | 控制常量完整性 | ❌ | TYPE_INJECT_TEXT/BACK_OR_SCREEN_ON/EXPAND_*/SET_DISPLAY_POWER/OPEN_HARD_KEYBOARD_SETTINGS/START_APP 均未使用 |

---

## 3. 问题清单

### 3.1 P0

#### P0-1 1 字节畸形控制事件触发 DataChannel 读 goroutine panic，整个进程退出

- **位置**：`streamAgent/eventParser.go:181-189`（`parseGetClipboardEvent`）、`streamAgent/eventParser.go:9-13`（`parseEvent`）、`streamAgent/agent.go:303-313`（`HandleEvent`）
- **函数**：`(*Agent).parseGetClipboardEvent` / `(*Agent).HandleEvent`
- **描述**：

```go
func (a *Agent) parseEvent(raw []byte) (sdriver.Event, error) {
    if len(raw) < 1 {
        return nil, fmt.Errorf("empty event data")
    }
...
func (a *Agent) parseGetClipboardEvent(raw []byte) (*sdriver.GetClipboardEvent, error) {
    // WS Packet: [Type 1]
    CopyKey := raw[1]           // ← 没有 len(raw) >= 2 检查
```

`HandleEvent` 作为 Pion DataChannel 的 `OnMessage` 回调被注册（`webRTCManager.setDataChannel` → `setDataChannelCallback`）。Pion `webrtc.DataChannel` 的 `readLoop` 是普通 goroutine，回调执行处**没有 recover**（已核对 `github.com/pion/webrtc/v4@v4.2.22` 的 `datachannel.go:320-333/438` 与 `go d.readLoop()`）。因此浏览器在 `control-ordered` 或 `control-unordered` 上发送一帧仅 1 字节的二进制 `0x08`，就会在 `raw[1]` 越界 panic，进程直接退出。`parseTouchEvent` 等虽然检查了长度，但 `parseGetClipboardEvent` 漏了。
- **影响**：任何能发送该 DataChannel 消息的客户端（正常 PIN 认证后的浏览器、或被 XSS/恶意脚本控制的页面、前端 bug 产生的截断帧）都能让整个 webscreen 进程崩溃，所有设备串流一起中断；这是远程可用性攻击面。
- **建议**：`parseGetClipboardEvent` 增加 `len(raw) < 2` 校验；`HandleEvent` 或 DataChannel 分发处加 `defer recover()`（至少记录并断开该订阅者）；对所有自定义二进制协议做统一长度校验与 fuzz 测试。
- **补充**：`parseUHIDInputEvent` 允许尾随字节、`parseUHIDCreateEvent` 的 name 前缀截断等（P2-13）不会 panic，但协议健壮性同样不足。

#### P0-2 视频读循环无读取超时、无帧看门狗，卡死后 `Alive()` 仍为 true，永久黑屏且无自愈

- **位置**：`sdriver/scrcpy/transferFrame.go:18-52`（`convertVideoFrame`）、`sdriver/scrcpy/driver.go:485-487`（`Alive`）、`streamAgent/agent.go:230-238`；`streamAgent/streaming.go:170-181` 只有计数
- **函数**：`convertVideoFrame` / `Alive` / `ServeVideoStream`
- **描述**：

```go
for {
    if _, err := io.ReadFull(da.videoConn, headerBuf[:]); err != nil { ... markDead; return }
    ...
    if _, err := io.ReadFull(da.videoConn, payloadBuf); err != nil { ... markDead; return }
    da.VideoChan <- AVBox{...}
}
```

整个路径没有 `SetReadDeadline`（grep 全仓库只有 listener 的 deadline），生产者也没有 `select { case <-ctx.Done(): }`。scrcpy 服务端编码器卡住、USB 抖动导致 socket 半开、`app_process` 存活但不再写视频时，`io.ReadFull` 永远阻塞：不触发 EOF、不 `markDead`、`Alive()` 永远 true；Agent 的新 `lastVideoNano` 只记录、不判断，没有超时→重建逻辑。驱动也不使用 `CloseRead`/`CloseWrite` 处理 half-close：scrcpy 收尾会 `shutdownInput/shutdownOutput` 三条 socket，驱动把任意方向的 EOF 直接当作整条流死亡，不区分"只关了写方向"。
- **影响**：用户看到永久定格/黑屏，浏览器刷新、重新连接都复用同一个"活着"的 Agent；只有改配置（触发 configKey 变化）或重启服务才能恢复。这是最典型的"静默失效且无自愈"。
- **建议**：给 video/audio/control 连接设置读 deadline（例如每包 5s 或按帧率动态 2×帧间隔）；增加无帧看门狗（`lastVideoNano` 超过 N 秒 → markDead + 通知上层重建）；生产者的 channel send 用 `select` 监听 ctx/done。

### 3.2 P1（逐条）

#### P1-1 控制通道设备消息帧格式错误：写剪贴板/使用 UHID 后控制读循环假死

- **位置**：`sdriver/scrcpy/transferFrame.go:143-171`（`transferControlMsg`）
- **函数**：`(*ScrcpyDriver).transferControlMsg`
- **描述**：

```go
header := make([]byte, 5) // Type (1) + Length (4)
...
msgType := header[0]
length := binary.BigEndian.Uint32(header[1:])
switch msgType {
case DEVICE_MSG_TYPE_CLIPBOARD:
    ...
default:
    if length > 0 {
        io.CopyN(io.Discard, da.controlConn, int64(length))
    }
}
```

反编译 `DeviceMessageWriter.write` 证实：

- `CLIPBOARD(0)`：`type + int length + text`
- `ACK_CLIPBOARD(1)`：`type + long sequence`（**没有 length**）
- `UHID_OUTPUT(2)`：`type + short id + short size + data`（**没有 4 字节 length**）

而 `Controller.setClipboard` 在 `sequence != 0` 时一定会 `send(createAckClipboard(sequence))`；`UhidManager` 也会回 `UHID_OUTPUT`。驱动把 ACK 的 sequence 低 4 字节当作长度、把 UHID_OUTPUT 的 `id<<16|size` 当作长度，随后 `io.CopyN` 一直读直到"长度"耗尽（可能是 4GB 级），读循环从此不再解析消息。注意 `DeviceMessageWriter` 对 ACK 分支使用 `BufferedOutputStream`，ACK 可能延迟到下一次写/缓冲刷新才真正进入 socket，因此不是"每次粘贴都立刻炸"，但**只要 ACK 或 UHID_OUTPUT 进入流就必然失步**；持续使用剪贴板/UHID 时很容易触发。
- **影响**：剪贴板"写入"之后，设备回传的剪贴板内容、UHID 输出、后续所有 device message 全部收不到；控制 goroutine 永久阻塞（不 markDead、不报错）；浏览器侧看起来控制仍可发送，但设备反馈永久丢失。
- **建议**：按 type 分支读：CLIPBOARD 读 4 字节长度 + 内容；ACK 读 8 字节并回传/忽略；UHID_OUTPUT 读 2+2+data，转发为 UHID 输出事件。加长度上限（如 1MB）防御。
- **证据**：同文件的 5 字节假设，以及 `control.go:127` 写入的 `Sequence` 来自浏览器，通常非 0。

#### P1-2 `Close()` 不保证停止 scrcpy 子进程，也不保证回收全部 goroutine

- **位置**：`sdriver/scrcpy/interface.go:94-111`（`Stop`）、`sdriver/scrcpy/local.go:220-230`（`stopLocalServer`）、`sdriver/scrcpy/adb.go:29-34`（`ADBClient.Stop`）、`transferFrame.go:85/101/133`、`cache.go:102/131`
- **函数**：`(*ScrcpyDriver).Stop` / `stopLocalServer` / `ADBClient.Stop` / `convert*` / `sendCachedKeyFrame`
- **描述**：
  - 本机模式只对 `exec.CommandContext(sh -c ...)` 的 `sh` 进程 `Kill()`，没有 `Setpgid`、没有 `cmd.Wait()` 同步、没有 pkill（注释明确说故意不做）；若 `sh` 未 exec 到 `app_process`，服务端成为孤儿，继续持有 `@scrcpy_00000000`。
  - host 模式 `ADBClient.Stop` 只 `adb reverse --remove` + `cancel()`；`cancel` 杀的是本地 adb client，设备端 `app_process` 是否退出取决于 adb shell/管道关闭后的行为，没有任何显式 kill/确认。
  - `Stop` 关闭三条 conn，但没有关闭 `VideoChan`/`AudioChan`/`ControlChan`，也没有 WaitGroup；`convertVideoFrame` 等在 `da.VideoChan <- ...` 上阻塞时，conn 关闭无法唤醒（channel 永远不会被关闭）。
  - `Agent.Close`（`agent.go:161-172`）虽然新增了 `done` 并让消费者退出，但**生产者**（驱动 reader、`sendCachedKeyFrame`、`go da.updateCache`、`StartScrcpyServer` 的 2 秒 goroutine、`abstractListener.connectAll`）仍不受它控制或没有 Join。
- **影响**：每次重建 Agent（改编码器/分辨率/断线）都可能留下一个设备端 scrcpy 进程 + 本机 goroutine；固定 scid 使得孤儿 server 占住 abstract socket，新 server `LocalServerSocket` 绑定失败，重连永久失败直到杀进程/重启。host 模式则可能残留远端 server 直到它下一次写 socket 失败（屏幕静止时可能很久）。
- **建议**：本机模式 `Setpgid: true` 后杀进程组并 `Wait`；host 模式记录远端 pid/用 `adb shell kill` 或至少确认 socket 关闭；所有 channel 在 Stop 时关闭（或生产者的 send 使用 `select { case <-stopCh: case ch <- ... }`）；引入 WaitGroup/`Close()` 阻塞到所有 goroutine 退出。

#### P1-3 固定端口 `27183` + 固定 `scid=00000000`：多设备并发串流不可用

- **位置**：`sdriver/scrcpy/driver.go:80`（`scid: "00000000"`）、`:113`（`localPort := SCRCPY_PROXY_PORT_DEFAULT`）、`:170`（`net.Listen("tcp", ":"+localPort)`）、`sdriver/scrcpy/config.go:13`
- **函数**：`New`
- **描述**：`GenerateSCID()` 已实现但被注释掉（`adbutils.go:27-32`、`driver.go:79`），所有会话共用 `scid="00000000"` 与主机端口 `27183`。`net.Listen(":27183")` 没有任何 SO_REUSEPORT。第二台 Android 设备的 `New()` 在 `Listen` 处直接失败；即使采用端口复用，`adb reverse` 也会把多台设备映射到同一 listener，导致流互相串。
- **影响**：设备列表支持多设备，但**同一时刻只能串流一台 Android 设备**；第二台在 `New()` 的 `Listen` 处报 `[scrcpy] Listen port failed: listen tcp :27183: bind: address already in use` 并直接失败。此外同一主机跑两个 webscreen 实例也会冲突。
- **建议**：为每个会话生成随机 scid（恢复 `GenerateSCID`）并向内核要空闲端口（`net.Listen("tcp", "127.0.0.1:0")` 后读取 `Addr().Port`，再传给 `adb reverse`）；host 模式监听 `127.0.0.1` 而不是 `0.0.0.0`。

#### P1-4 scrcpy 启动握手不健壮：2 秒盲等、5 秒绝对 deadline、错误被忽略、失败 goroutine 残留

- **位置**：`sdriver/scrcpy/adb.go:66-84`（`StartScrcpyServer`）、`sdriver/scrcpy/driver.go:402-424`（`New`）、`:176-196`（失败清理）
- **函数**：`ADBClient.StartScrcpyServer` / `New`
- **描述**：

```go
func (c *ADBClient) StartScrcpyServer(options map[string]string) error {
    cmdStr := toScrcpyCommand(options)
    go func() {
        time.Sleep(time.Second * 2)
        err := c.adb("shell", cmdStr)
        ...
    }()
    return nil   // 永远不返回错误
}
```

`driver.go:403` 直接丢弃返回值；`New` 只给 TCP listener 设了 5 秒**绝对** deadline（`SetDeadline` 之后三次 Accept 共享同一个到期时刻），而 server 启动前还固定睡 2 秒。慢设备上 `adb shell` 启动 + app_process + 编码器初始化经常超过 5 秒，第一次 Accept 超时；随后 `New` 返回失败、`cleanupTunnel` 只删 reverse，**不会 cancel adbClient 的 ctx**，那个 2 秒后启动的 `adb shell` goroutine 仍会执行/或已经启动了一个 server。Agent 层再重试 3 次，可能同时拉起多个 server。
- **影响**：随机出现 "failed to ensure agent: EOF/超时"，首次连接失败率高；失败尝试越多，设备端残留 scrcpy server 越多，进一步加剧端口/socket 竞争；错误信息无法定位是 push、reverse 还是 server 启动失败。
- **建议**：`StartScrcpyServer` 返回启动结果；用 ctx/超时控制 `adb shell`；listener 每轮 Accept 重新设 deadline（或在 Accept 前后用最新时间）；失败路径 cancel adbClient 并清理远端进程；不要用固定 sleep，改为轮询/等待连接。

#### P1-5 `LinearBuffer` 越界 panic、回绕覆盖在途帧，且帧大小无上限

- **位置**：`sdriver/comm/linearBuffer.go:20-29`，调用点 `sdriver/scrcpy/transferFrame.go:46`、`:124`、`sdriver/linux/driver.go:143`
- **函数**：`(*LinearBuffer).Get` / `convertVideoFrame` / `convertAudioFrame`
- **描述**：

```go
func (lb *LinearBuffer) Get(length int) []byte {
    if lb.offset+length > lb.size {
        start := 0
        lb.offset = length
        return lb.buf[start:lb.offset]
    }
    start := lb.offset
    lb.offset += length
    return lb.buf[start:lb.offset]
}
```

  - `length > lb.size` 时 `lb.buf[0:length]` 直接 slice bounds panic；视频 20MB、音频 4MB、Linux 16MB，只要服务端发来一个超过上限的"帧"（损坏头/异常大 IDR/恶意 server）进程就崩。
  - 回绕时直接复用 buffer 起始地址，而此前交给 `VideoChan` 的切片仍引用同一底层数组；`VideoChan` 容量 10，消费慢时回绕会**静默覆盖**队列中尚未编码的帧，产生花屏/绿块，且没有任何错误。
  - `Get(0)` 返回零长度切片，紧接着 `payloadBuf[4]`（`transferFrame.go:63`）panic。
  - 没有清零/校验 `header.Size`；`uint32` 到 `int` 的转换在 32 位平台还可能为负。
  - 缓冲区大小固定、不会动态增长（视频 20MB、音频 4MB、Linux 16MB），所以内存占用有上限；代价是回绕覆盖而不是扩容，且无法容纳超限帧。
- **影响**：视频/音频数据静默损坏（难以定位的花屏），或整个进程崩溃。
- **建议**：`Get` 检查 `length <= size` 并对超限返回错误；每条帧独立分配或使用引用计数/帧池；`convertVideoFrame` 校验 `frameSize >= 5 && frameSize <= maxFrameSize`；音频 `Get` 同样做上限。

#### P1-6 音视频时钟不同源：`UseLocalTimestamp=false` 时 A/V 恒定错位，`AVSync` 选项无实际作用

- **位置**：`streamAgent/streaming.go:69-75`（视频）与 `:131-166`（音频）、`streamAgent/agent.go:96`；WebRTC 侧 `webservice/webRTCManager.go:732-746`（仅 streamID）
- **函数**：`ServeVideoStream` / `ServeAudioStream` / `createAVTrack`
- **描述**：

```go
// video
case false:
    exactRtpTimestamp = uint32((vBox.PTS * 90) / 1000)  // 设备单调时钟 µs
// audio
elapsedUs := time.Since(sa.startTime).Microseconds()    // Agent 启动时刻
realLocalRTP := uint32((elapsedUs * 48) / 1000)
```

  - 视频的 `vBox.PTS` 来自 scrcpy 服务端 MediaCodec 的 `presentationTimeUs`（设备开机以来的单调时间，通常是数小时到数天）；音频起点是 `sa.startTime`（本次 Agent 启动）。两者 epoch 相差可达数小时，换算成 RTP 后 WebRTC 侧 A/V 偏移恒定存在。
  - 音频**完全不看** `UseLocalTimestamp`，也不看 `aBox.PTS`；只有视频受该选项影响，因此选项切换只改变视频时钟源，会改变音画相对关系。
  - `AVSync` 在 Agent 里只被 `log.Printf`（`agent.go:96`），没有参与任何时间戳计算；WebRTC 层仅把 video/audio 的 streamID 设成相同 mark，这只是让浏览器把两条 track 归到同一流，不修正时间戳。
  - 当 `UseLocalTimestamp=true` 时，视频时间戳取的是"消费/packetize 时刻"而非采集时刻；若 `videoCh` 有积压，视频时间会被压缩，音频则按固定 960 递增，二者会漂移。
- **影响**：观看视频时音画不同步（可能几秒），`AVSync` 开关给人"已经同步"的错觉；`UseLocalTimestamp` 的行为与文档描述不符。
- **建议**：统一时间线（音频也用设备 PTS，或在 Agent 内把设备 PTS 减去会话起始 PTS，映射到本地时钟）；`AVSync` 真正实现（基于 RTCP SR/NTP 或音频 jitter buffer）；音频帧时长从 Opus TOC/`durationUs` 推导，而不是固定 960。

#### P1-7 UHID 能力误报：点击 HID 输入可能导致整个 scrcpy server 退出、视频永久定格

- **位置**：`sdriver/scrcpy/driver.go:444-456`（`da.capabilities.CanUHID = true` 无条件）
- **函数**：`New`
- **描述**：只要 control conn 建立，就上报 `CanUHID=true`、`CanClipboard=true`，不探测 `/dev/uhid` 是否存在/可打开，也不检查服务端是否支持 UHID。host 模式（adb shell，uid shell）下若内核无 uhid、SELinux 限制或设备节点权限异常，服务端 `UhidManager.open` 抛 EACCES，Controller 线程致命异常会终止整个 server；仓库 `doc/android-apk.md:97-118` 记录过完全相同的现象。本机模式加了 uhid 组只覆盖了"有 /dev/uhid"的情况。
- **影响**：用户点一次虚拟鼠标/键盘，视频永久定格，会话死亡，必须重连（重连后 UI 仍然显示支持，可能再次触发）。
- **建议**：本机模式探测 `/dev/uhid` 可打开；host 模式通过 `adb shell test -r /dev/uhid && id -G` 或服务端能力协商探测；探测失败时 `CanUHID=false` 并在 UI 中禁用；服务端 UHID 错误应只影响 UHID，不应杀死整条流（需 scrcpy 侧或客户端规避）。

#### P1-8 `InitDriver` 连接建立阶段没有超时，可无限阻塞调用方（且调用方持全局锁）

- **位置**：`sdriver/scrcpy/driver.go:412-457`（listener deadline 只覆盖 Accept）、`:507-537`（`assignConn`/`readDeviceMeta` 内 `io.ReadFull`，无 deadline）、`:588-597`（`readCodecID`）、`streamAgent/agent.go:124-138`（3 次重试）
- **函数**：`New` / `assignConn` / `readDeviceMeta` / `readCodecID` / `InitDriver`
- **描述**：`Accept` 有 5s/15s 超时，但 Accept 之后读取 device name、codec id 的 `io.ReadFull` 没有 deadline，也没有 ctx 可取消。若 server 在发送 device name 后卡住（或 dummy 字节配置错误导致等待错位），`InitDriver` 永不返回。调用方 `webservice.WebRTCManager.ensureAgent` 在持有 `manager.Lock()` 的情况下调用 `InitDriver`（`webRTCManager.go:404-480`），因此一个卡住的设备会阻塞整个 manager 的所有设备。
- **影响**：任意设备/任意 scrcpy server 异常都会把控制面锁死，表现为所有 API/新连接挂起；进程不会崩溃但无法自愈。
- **建议**：给每条 conn 加读 deadline（含元信息阶段）；`New` 接受 `context.Context` 并 `SetDeadline`/`DialContext`；`InitDriver` 立即返回错误而不是无限等待；调用方不要在全局锁内做网络 IO。

#### P1-9 音频通道错误处理：payload 错误被丢弃、配置帧被当样本、音频 EOF 杀死整个会话（无独立恢复）

- **位置**：`sdriver/scrcpy/transferFrame.go:109-140`（`convertAudioFrame`，重点 `:127`）、`:114-117`（`markDead`）、`streamAgent/streaming.go:117`、`:151`
- **函数**：`convertAudioFrame` / `ServeAudioStream`
- **描述**：

```go
_, _ = io.ReadFull(da.audioConn, payloadBuf)   // 错误直接丢弃
...
da.AudioChan <- AVBox{Data: payloadBuf, PTS: header.PTS, ...}
```

  - payload 读失败后不检查，继续把（部分）buffer 当完整 Opus 包发下去，然后下一轮从头读 header，流从此错位，最终 `Get` 可能拿到巨大长度或 panic。
  - 音频流开头的 OpusHead（config packet，带 `1<<62`）被原样当作普通 Opus 包送入 `OpusPayloader`，浏览器解码器会收到一个非 Opus 帧。`header.IsConfig` 在音频路径中完全未使用。
  - 音频 conn EOF 直接 `markDead("音频流中断")`（`:116`），导致视频/控制一起被判定死亡；音频是可选通道，不应拖垮视频。
- **影响**：音频噪声/无法解码；一次音频抖动或设备切音频路由就会触发整会话重建；没有"只恢复音频"的路径。
- **建议**：检查 `ReadFull` 错误并 markDead/重连；用 `IsConfig` 处理音频 config（初始化解码器或缓存 OpusHead）；音频 EOF 只标记音频不可用，视频/控制继续；提供音频独立重连（重新打开 audio socket 或重启 scrcpy audio 流）。

#### P1-10 控制通道写入错误被吞掉、`SendEvent` 恒返回 nil、无写 deadline

- **位置**：`sdriver/scrcpy/interface.go:35-63`（`SendEvent` 永远 `return nil`）、`sdriver/scrcpy/control.go:35/54/72/103/136/154/209/237/255/268`（每个 `Write` 只 `log.Printf`）
- **函数**：`(*ScrcpyDriver).SendEvent` 及所有 `Send*`
- **描述**：每个发送函数在 `da.controlConn.Write` 失败时只打印日志；`SendEvent` 不返回子调用错误，因此 `Agent.HandleEvent`（工作树 `agent.go:317-320` 已尝试记录错误）永远收不到失败。control conn 断开后用户继续点击/拖动，全部静默丢弃。没有 `SetWriteDeadline`，server 不读时 `Write` 可永久阻塞调用方（浏览器 DataChannel 回调）。
- **并发安全补充**：Go 的 `net.Conn` 允许并发 `Write`，`TCPConn`/`UnixConn` 内部有写锁，因此多个订阅者同时 `SendEvent` **不会产生字节级交错**；但本项目没有应用层串行化/序列号/背压，多个浏览器的完整事件包可以任意穿插（例如 A 的 UHID_CREATE 与 B 的 UHID_DESTROY），且触摸移动事件没有合并/丢弃策略，慢设备上会堆积。
- **影响**：控制失效无任何用户可见提示；异常 server 会导致信令 goroutine 卡死；排障只能翻日志；多浏览器并发操作存在语义交错风险。
- **建议**：各 `Send*` 返回 error 并向上传递；写失败 `markDead`（或至少通知前端）；设置写 deadline；对触摸移动做节流/丢弃策略而不是阻塞。

#### P1-11 Linux Recorder 监听 `0.0.0.0:27184` 且无认证：局域网可看桌面、注入键鼠

- **位置**：`linuxRecorder/session.go:144-160`（`net.Listen("tcp", ":"+port)`）、`linuxRecorder/inputController.go:110-158`（同一 conn 读控制事件）、`sdriver/linux/driver.go:100`（客户端 dial `127.0.0.1`）
- **函数**：`(*Session).WaitTCP` / `(*InputController).ServeControlConn`
- **描述**：recorder 绑定所有网卡，先 accept 一个连接，然后用同一个 TCP 连接既推视频又接收输入事件；没有任何 token/认证。客户端其实只连 `127.0.0.1:27184`。
- **影响**：任何能访问主机 27184 端口的人都可以读取桌面画面（可能包含敏感信息）并注入键鼠；这是 LAN 级安全暴露。Linux 驱动默认被 `HideLocalDesktop()` 隐藏，但可通过环境变量恢复，且 fpk/docker 若暴露在网络命名空间同样可达。
- **建议**：绑定 `127.0.0.1`；或加随机 token（driver 启动 recorder 时生成并传入/环境变量）；对输入通道做认证与限速。

#### P1-12 Linux Recorder 启动时删除用户真实 Wayland/Sway/X11 socket，可能破坏本机桌面

- **位置**：`linuxRecorder/sessionWayland.go:26-35`、`linuxRecorder/session.go:250-283`（`CleanUp` 删除 `X<n>`/`.X<n>-lock`）
- **函数**：`initWaylandEnv` / `CleanUp`
- **描述**：`initWaylandEnv` 在 `XDG_RUNTIME_DIR` 下 glob 并删除 `wayland-[0-9]*` 和 `sway-ipc.*.sock`，注释说是"清理残留"，但该目录也可能是**当前用户真实桌面会话**的运行时目录（特别是以 root 启动但继承了用户环境、或用户手工运行场景）。`CleanUp` 还会删除 `/tmp/.X11-unix/X99` 和 `.X99-lock`，没有确认这些 socket 是否属于本 Session。
- **影响**：启动一次 Linux 投屏可能把主机上正在运行的 Wayland/Sway 会话 socket 删除，导致桌面应用失联/无法新建连接；X11 清理可能误删其他实例的锁文件。属于数据/会话破坏级。
- **建议**：使用独立的 `XDG_RUNTIME_DIR`（如 `/run/webscreen/<session>`）与独立的 `WAYLAND_DISPLAY`/`SWAYSOCK`，绝不在用户目录里 glob 删除；清理只删除本 Session 记录的文件（用 `os.Remove` 前校验 owner/pid/inode），X11 用独立 display 号（如 :100+）并校验 lock 内容。

#### P1-13 `InitDriver` / `Start` 对 nil `DriverConfig`、nil driver 不设防（拒绝单个客户端；后台 goroutine 调用可崩进程）

- **位置**：`streamAgent/agent.go:104-105`（`InitDriver` 写 map）、`:122`、`:150-156`（sunshine 后 nil driver）、`:278-283`（`Start` 无 nil 检查）
- **函数**：`(*Agent).InitDriver` / `(*Agent).Start`
- **描述**：

```go
func (sa *Agent) InitDriver(finalCodec webrtc.RTPCodecParameters) error {
    sa.config.DriverConfig["webrtc_codec_level"] = fmt.Sprintf(...)  // nil map → panic
...
case DEVICE_TYPE_SUNSHINE:
    sunshine.SSTest()
sa.driverCaps = sa.driver.Capabilities()   // sa.driver == nil → panic
```

`AgentConfig` 由 WebSocket JSON 反序列化，`driver_config` 缺失/为 null 时为 nil map；`webservice/handleScreen.go` 只在 H.265 fallback 分支补建 map。当前 `ensureAgent` 在 HTTP handler 同步调用，`gin.Default()` 的 Recovery（`webmaster.go:88`）会兜住 panic，所以默认表现为**该次连接失败**而非进程退出；但同样的调用一旦出现在 supervisor/定时器/其它后台 goroutine（工作树正在新增这些文件），panic 就无人 recover，会终止进程。`DEVICE_TYPE_SUNSHINE` 与 `Start()` 的 nil driver 同理。
- **影响**：单个客户端可反复触发初始化失败（DoS/日志刷屏）；后台重建路径下会升级为进程崩溃；`sunshine` 分支一触即崩。
- **建议**：`InitDriver` 入口确保 `DriverConfig` 非 nil；`InitDriver`/`Start` 对 nil driver 返回错误；`sunshine` 分支直接返回"未实现"；调用方反序列化后初始化 map，并在后台 goroutine 入口加 recover。

### 3.3 P2

下表按"位置（函数） | 问题 | 影响"组织，均为 P2；每条均可在标注行找到对应代码。

| # | 位置（函数） | 问题 | 影响 |
|---|---|---|---|
| P2-1 | `sdriver/scrcpy/interface.go:65-84`（`RequestIDR`） | `LastIDRRequestTime` 从未赋值（`:83` 注释），2 秒节流分支永不命中；每次 PLI 都发 `RESET_VIDEO` | PLI 风暴时反复重置编码器，黑帧/码率尖峰；缓存关键帧分支几乎不可达 |
| P2-2 | `sdriver/scrcpy/transferFrame.go:84/97`（`convertVideoFrame`） | 每个 config packet `go da.updateCache(payloadBuf)`；goroutine 与下一次 `videoBuffer.Get` 竞争同一底层数组，且 updateCache 未完成时 IDR 已到 | 旋转/分辨率切换时可能用旧 SPS 拼新 IDR；数据竞争（需 `-race`）；goroutine 数量随 config 包增长 |
| P2-3 | `sdriver/scrcpy/transferFrame.go:41/76`、`cache.go:11-132`、`driver.go:539-568`（`LastPTS`/`LastIDR`/`updateSize`） | `LastPTS`/`LastIDR` 写入不加 `cacheMutex`，而 `sendCachedKeyFrame` 在 `RLock` 下读；`mediaMeta.Width/Height` 被视频 goroutine 写、被 `MediaMeta()` 读 | 数据竞争；缓存帧可能被截断/撕裂；`go test -race` 会报 |
| P2-4 | `sdriver/scrcpy/transferFrame.go:63`、`cache.go:18-20`、`pruneVideoFrame.go:24`、`linux/driver.go:157-166`（NAL 解析） | 全部硬假设 4 字节起始码；3 字节起始码时 `payloadBuf[4]` 错位，`updateCache` 的 `end+4` 跳过 NAL 数据，`PruneSEI` 误判 | 部分编码器/容器输出 3 字节起始码时花屏、缓存错误、关键帧丢失 |
| P2-5 | `sdriver/scrcpy/transferFrame.go:72-99`（关键帧分支） | 只处理 H.265 IDR 19/20/21；BLA 16/17/18 落入 `default: continue` 被丢弃；H.264 只处理 5；PPS(8/34) 在关键帧分支落 `default` 被 continue（若未先经过 config 包则丢失） | 某些 HEVC 编码器/低延迟配置下首帧或关键帧被丢，黑屏直到下一关键帧 |
| P2-6 | `sdriver/scrcpy/cache.go:90-121`（`sendCachedKeyFrame`/`sendWithCachedConfigFrame`） | 缓存的 VPS/SPS/PPS 为空时仍 append `startCode`，导致 IDR 前出现 2~3 个连续空 NAL 起始码；`sendWithCachedConfigFrame` 在 `RLock` 外读 `da.LastVPS`（`:112`） | 严格解码器可能报错；竞态（已列 P2-3） |
| P2-7 | `sdriver/scrcpy/driver.go:425-432`（`readDeviceMeta` 失败路径） | `readDeviceMeta` 失败 return 时 `da.videoConn` 尚未赋值，`defer` 的 cleanup 不会关闭这个局部 conn；`assignConn` 对未知 codec 静默丢弃 conn，也不关闭 | 每次失败/未知 codec 泄漏 1 个 FD；多次重连可能耗尽 fd |
| P2-8 | `sdriver/scrcpy/local.go:105-147`（`abstractListener`） | `closed bool` 被 Accept/Close 并发读写无同步；`Close` 不关闭队列中已 dial 的 conn；connectAll 失败时只入队一个 nil，其余 Accept 各等 15s；Close 后仍可能 Accept 到 conn | 数据竞争；失败路径 FD 泄漏；失败检测可长达 15~30s；本地重连变慢 |
| P2-9 | `sdriver/scrcpy/adbutils.go:27-32` | `GenerateSCID` 实现后未使用（`driver.go:79` 注释） | 死代码，且直接导致固定 scid 的多设备问题（P1-3） |
| P2-10 | `sdriver/scrcpy/driver.go:380-385`（`new_display` 参数） | scrcpy 的 `new_display` 语法是 `WxH[/dpi]`；代码传 `resolution + "/" + max_fps`，120 被当成 dpi；resolution 为空时生成 `/120` | 虚拟显示 DPI 错误/参数解析失败；开启 new_display 时可能起不来 |
| P2-11 | `sdriver/scrcpy/driver.go:201-225`（默认参数） | 未配置时 `max_size=3840`、`max_fps=120`；UI 默认码率 8M 但代码缺省 4M；`video` 选项被强制 `"true"`（`:94-96`） | 与设备原生分辨率/用户预期不符，低端设备过载；用户无法关闭视频 |
| P2-12 | `sdriver/scrcpy/driver.go:564-568`（`updateSize`） | 只更新 `mediaMeta`，不向前端通知；`handleScreen` 在 Start 后立即把 `media_meta` 发给浏览器，此时首包 SPS 往往还没到，宽高为 0；旋转后浏览器仍用旧宽高 | 前端输入坐标缩放错误（尤其旋转后）；UI 显示分辨率不准 |
| P2-13 | `streamAgent/eventParser.go:117-148`（`parseUHIDCreateEvent`） | 把 10 字节 `"webscreen "` 前缀拼进 name 后 `uint8(len(name))` 截断；`control.go:165` 又二次截断；`SendUHIDInputEvent` 使用 `e.Size` 而不校验 `len(e.Data)`，Data 不足时补零、Data 过长时静默截断 | 设备名被截断/长度字段与实际不一致；HID 报告可能错位，表现为按键粘滞或无效 |
| P2-14 | `sdriver/scrcpy/control.go:31-32`（`SendTouchEvent`） | 第 28-32 字节（actionButton）又写了一遍 `e.Buttons`；注释仍写"固定 28 字节" | 鼠标/触摸混合场景下服务端收到错误的 actionButton，可能导致拖拽/按钮状态异常 |
| P2-15 | `streamAgent/streaming.go:80-88`、`:154-161`（`WriteRTP` 失败） | 任意一次写失败直接 `return`，视频/音频 goroutine 永久退出；Agent 的 `Alive()` 仍为 true，不会重建 | 浏览器刷新/网络抖动导致共享 agent 的视频永久停更（其他订阅者一起黑屏） |
| P2-16 | `streamAgent/streaming.go:23-30`、`:101-111`、`:122-129`（select 读已关闭 channel） | `select` 从已关闭的 channel 读到零值 `AVBox`，没有 `ok` 判断，可能忙循环；dummy/linux 关闭 channel 后尤为明显 | CPU 空转；发送空帧/空音频；日志刷屏 |
| P2-17 | `streamAgent/agent.go:161-172`、`:278-293`（`Close`/`Start`） | `closeOne` 保证只关一次 `done`，但 `Start` 不检查 `closed`；Close 与 `go Start` 可并发，Start 可能在 Close 之后启动 goroutine 并向已 Stop 的 driver RequestIDR；`closed` 字段赋值后从未读取；`driver`/`videoCh`/`controlCh`/`startTime` 的写入与 `Close`/`Stats`/`HandleEvent` 的读取无同步 | 生命周期竞态；偶发启动即死/向关闭连接写入；`-race` 可复现 |
| P2-18 | `streamAgent/agent.go:104-122`（`InitDriver`） | 直接修改调用方传入的 `DriverConfig` map（`webrtc_codec_level`、`deviceID`），污染 `agentConfigKey` 的输入语义；若调用方复用该 map 计算 key，会出现无意义重建 | 配置键漂移/不必要的重建（当前 handleScreen 每次新建 map，暂未触发，但脆弱） |
| P2-19 | `sdriver/linux/driver.go:47-112`、`:344-349`（`New`/`Stop`） | `LocalStartRecorder` 启动的 `*exec.Cmd` 没有保存，Stop 只关 conn 并 `os.Remove("recorder")`（实际文件在 `os.TempDir()/recorder`）；下一会话同端口可能撞上未退出的 recorder | recorder 进程泄漏/端口占用；`os.Remove` 误删当前目录同名文件 |
| P2-20 | `sdriver/linux/driver.go:288-349`（`GetReceivers`/`Capabilities`/`MediaMeta`/`RequestIDR`） | 返回 nil audio/control channel；`CanControl=true` 但无 feedback 通道；`MediaMeta` 固定 1920x1080；`RequestIDR` 空实现；没有 `Alive()` | 无音频；坐标缩放可能错；关键帧请求无效；recorder 崩溃后 agent 永远"活着" |
| P2-21 | `linuxRecorder/session.go:144-160`、`linuxRecorder/recorder.go:25`、`linuxRecorder/utils.go:84-90` | `WaitTCP` 设 10s deadline，而 driver 只重试连接 5s；`strings.Split(*resolution,"x")[1]` 对非法格式直接 panic；`HasEncoder` 每次会话对每个候选编码器跑一遍 ffmpeg | 启动竞态/超时；错误配置导致 recorder 崩溃；会话启动慢（累计数秒） |

### 3.4 P3（简要表）

| # | 位置（函数） | 问题 |
|---|---|---|
| P3-1 | `sdriver/comm/h264SPS.go:9-221`（`ParseSPS_H264`） | 未去除 emulation prevention bytes；裁剪固定按 4:2:0（`:156-163`）；所有 `Read*` 错误被忽略；`estimateFrameRate`（`:353-376`）按分辨率猜 25/24fps；`levelToString` 只用于显示 |
| P3-2 | `sdriver/comm/h265SPS.go:104-105`（`ParseSPS_H265`） | `width - crop*subWidthC` 为 uint32，裁剪参数异常时下溢成巨大值；`FrameRate` 永远 0；`parseProfileTierLevel` 对 `maxSubLayersMinus1` 未做上界校验 |
| P3-3 | `sdriver/scrcpy/pruneVideoFrame.go:8-70`（`PruneSEI`） | 只在"关键帧且首个 NAL 是 SEI"时调用（`transferFrame.go:79`），普通 SEI/AUD 不会清理；4 字节起始码假设；函数注释与行为不符 |
| P3-4 | `streamAgent/streaming.go:77-90`、`sdriver/types.go:15-19` | `AVBox.NoDuration` 全链路未使用；config keyframe 被计入视频帧数、占用时间戳；`AVBox.PTS` 文档说"相对开始时间"，实际 scrcpy 是设备单调绝对时间，Linux recorder 是墙钟绝对时间（三种语义） |
| P3-5 | `sdriver/scrcpy/messages.go:52-59`、`sdriver/events.go:51-61`、`linuxRecorder/events.go:5-9`、`linuxRecorder/keyCodeActions.go` | 同一组常量（clipboard type、button、action、packet type）在 3 个包重复定义，且数值来源不一；`TYPE_INJECT_TEXT/BACK_OR_SCREEN_ON/EXPAND_*/SET_DISPLAY_POWER/OPEN_HARD_KEYBOARD_SETTINGS/START_APP` 未使用 |
| P3-6 | `sdriver/linux/sendEvent.go:83-254` vs `linuxRecorder/keyCodeMaps.go:58-179` | 两套 Android→X11 键码映射重复且不一致：`keyCodeMaps.go:128` 把 `117: 133`（META_LEFT）写进了上一行注释，导致 X11 路径 META_LEFT 缺失；sendEvent 的 `AndroidKeyCodeToX11` 是死代码 |
| P3-7 | `sdriver/scrcpy/cache.go:9`、`transferFrame.go:63`、`pruneVideoFrame.go:24`、`linux/driver.go:250`、`dummy/driver.go:378` | 4 字节起始码字面量/变量分散重复；建议统一 `annexB` 工具包 |
| P3-8 | `sdriver/scrcpy/transferFrame.go:12-107` vs `sdriver/linux/driver.go:128-283` vs `sdriver/dummy/driver.go:201-265` | 三份 NAL 类型判断/关键帧缓存/SEI 过滤逻辑重复，行为已经分叉（Linux 保留起始码、scrcpy 去掉起始码；Linux 丢弃 SEI、scrcpy 有时保留） |
| P3-9 | `sdriver/scrcpy/structs.go:1-54` | `ScrcpyOptions`、`ScrcpyVideoMeta`、`ScrcpyAudioMeta`、`OpusHead`、`WebRTCFrame`、`WebRTCControlFrame` 全部未被引用（死代码） |
| P3-10 | `sdriver/scrcpy/driver.go:501-504`、`:610-613`、`sdriver/linux/utils.go:11-34`、`sdriver/linux/ssh.go`、`dummy/driver.go:297-375`、`linuxRecorder/utils.go:158-169` | `ShowDeviceInfo`/`ShowFrameHeaderInfo`/`readVideoMeta`/`readHeader`/`GetTMPDir`/`PushAndStartRecorder`/`fetchMediaMeta`/`splitAnnexB`/`GetNalType` 无调用者 |
| P3-11 | `sdriver/scrcpy/config.go:19-24`、`:121-127`、`sdriver/scrcpy/bin/scrcpy-server-v4.0`、`-v4.1` | 只 embed 5.0.1，但仓库保留 4.0/4.1 两个 jar（约 1.4MB 死资源）；start_app 配置整段注释 |
| P3-12 | `sdriver/scrcpy/interface.go:31-33`、`:27-29`；各驱动的 `UpdateDriverConfig` | `Pause` 为空、`UpdateDriverConfig` 不在 `SDriver` 接口内且无调用者 |
| P3-13 | `sdriver/scrcpy/local.go:293-327`（`LocalVideoEncoderList`） | 正则按行匹配 `<MediaCodec ...>`，多行 XML 会漏；`sync.Once` 永久缓存，编码器变化不刷新 |
| P3-14 | `sdriver/linux/driver.go:220`（`log.Println("Received SEI/AUD:", string(nalData))`） | 每个 SEI/AUD 打印二进制内容，日志污染/性能损失 |
| P3-15 | `utils/adb.go:30-49`、`:65-85` | 优先使用 CWD 下的 `adb`（可被工作目录投毒）；HTTP 明文下载 platform-tools 且无校验和、`http.Get` 无超时；解压只取 basename，权限位依赖 zip |
| P3-16 | `sdriver/sunshine/test.go:24-29`、`:256-273` | 硬编码 IP `192.168.0.61`、端口、PIN `1234`；HTTP 配对；`ecbEncrypt/Decrypt` 对非 16 字节倍数会 panic；`rand.Read` 错误忽略；`decResp[:48]` 可能越界 |
| P3-17 | `sdriver/dummy/driver.go:40-64`、`:139-271` | 整个 dummy 驱动不可达（`agent.go:107-114` 注释）；`Start()` 无 error 返回与 `SDriver` 签名不符（代码仍能编译是因为未使用）；`Stop` 后不能重启 |
| P3-18 | `sdriver/scrcpy/driver.go:76-77`、`driver.go:462-471` | video 20MB/audio 4MB 固定缓冲；read buffer 只在连接建立后设置，abstract/unix socket 上没有等价调优；`SetReadBuffer` 错误忽略 |
| P3-19 | `sdriver/scrcpy/driver.go:107-111`、`:127-149` | 每次 New 都读 embed jar 并写盘（本机模式 733KB/次），无 hash/版本校验；host 模式临时文件 `os.TempDir()/scrcpy-server` 固定名，多实例并发写会互相覆盖 |
| P3-20 | `sdriver/scrcpy/adbutils.go:62-72`、`:75-82` + `adb.go:198-232` | `scrcpyParamsToArgs` 依赖 map 迭代顺序（非问题但不可复现）；`AppList` 用硬编码 `"adb"` 而非 `GetADBPath`，且无调用者 |
| P3-21 | `streamAgent/agent.go:175`、`:44-57`（`Stats`/`closed`） | `closed` 赋值后未读取；`Stats` 中 `LastError` 注释说"deduplicated by the caller"，但 `RecordError` 不判重，任何高频错误都会覆盖最后一条，丢失信息 |
| P3-22 | `streamAgent/eventFeedback.go:15-56` | `default:` 只打日志；若未来新增 driver 事件类型（UHID_OUTPUT 等）不会转发；`yield` 返回 false 时正常退出 |
| P3-23 | `streamAgent/config.go:3-28` | `websocket_instead_of_webrtc` 选项描述"no real effect yet"，实际确实无效；`av_sync` 默认 false，与 P1-6 叠加 |
| P3-24 | `sdriver/scrcpy/control.go:165-169`（`SendUHIDCreateEvent`） | `nameSize := uint8(len(e.Name))`；若 `ReportDescSize` 与实际 `len(ReportDesc)` 不一致，`totalSize` 与实际写入不一致（可能短写） |
| P3-25 | `sdriver/scrcpy/driver.go:527-537`（`readDeviceMeta`） | `deviceName` 未 trim NUL，日志中带 64 字节含 `\x00`；未校验 UTF-8 |
| P3-26 | `linuxRecorder/session.go:193-224`、`recorder.go:75` | `ServePushFrames` 的 PTS 是墙钟微秒（绝对），与其他驱动语义不同；每个 NAL 一帧、每个 NAL 一个 header；`go session.RunCmd("xterm")` 无条件启动终端，headless 环境可能刷错误 |

---

## 4. 明确缺失的能力

1. **首帧等待**：`Agent.Start` 发完 `RequestIDR(true)` 就返回；没有首帧超时、首帧失败上报、重试；浏览器可能长时间黑屏。
2. **无帧监测/看门狗**：没有"最近 N 秒无视频帧 → 重建/通知"的逻辑；`lastVideoNano` 只用于诊断快照，未被任何监督逻辑消费。
3. **音频独立恢复**：音频断开/写失败没有单独重建路径；音频 EOF 会杀掉整条视频会话。
4. **Agent 重建退避**：`InitDriver` 固定 3 次、固定 0.5s/1s 睡眠；没有指数退避、抖动、熔断和重建次数上限；上层每次新订阅者都可能立即重试。
5. **读/写超时与半开连接检测**：没有任何 `SetReadDeadline`/`SetWriteDeadline`/TCP keepalive；无法区分"暂时无帧"和"连接已死"。
6. **PLI 节流/缓存优先**：`LastIDRRequestTime` 未更新，缓存关键帧路径实际失效；每次 PLI 触发重量级 reset。
7. **设备消息完整处理**：ACK_CLIPBOARD、UHID_OUTPUT 未实现；剪贴板写入后控制通道失步。
8. **多设备并发**：固定 scid/端口，无会话级端口分配；第二台 Android 设备无法串流。
9. **AVSync 真实现**：没有统一时间线、RTCP SR/NTP 映射、音频 jitter buffer；`AVSync` UI 选项无效。
10. **旋转/分辨率切换通知**：`updateSize` 只改内部字段，不推送前端；输入坐标可能仍按旧尺寸缩放。
11. **音频 config / AAC 回退**：OpusHead 未处理；设备不支持 Opus 时直接禁用音频而非 `audio_codec=aac`；streamAgent 强制 Opus payloader。
12. **UHID 能力探测与输出通道**：`CanUHID` 恒 true；无 `UHID_OUTPUT` 处理；无键盘 LED/手柄反馈。
13. **控制消息补全**：文本注入、显示电源、通知面板、硬键盘设置、start_app 均未实现。
14. **视频损坏恢复**：没有基于 SPS/解码错误/帧间隔的自愈；只有 `RESET_VIDEO` 这一个重手段。
15. **Linux 驱动能力**：无音频、无编码器/分辨率探测、无 recorder 生命周期管理、无 Alive；远程模式实际不可用。
16. **安全**：Recorder 端口无认证且绑 0.0.0.0；host 模式 scrcpy listener 也绑 0.0.0.0（`driver.go:170`），LAN 上可抢连接/读流；ADB 下载无签名校验。
17. **用户可见错误**：控制写失败、编解码异常、音频失败大多只进日志；前端只能靠 `TextMsgEvent` 偶发 toast。
18. **诊断统计的消费端**：工作树新增了 `Agent.Stats()`，但本报告范围内没有超时判定/自动恢复；若 supervisor 已实现，应把 `VideoAgeMS`/`FirstFrameMS` 接成告警与重建触发。

---

## 5. 代码重复点

1. **NAL 类型/关键帧判定**：`sdriver/scrcpy/transferFrame.go:54-99`、`sdriver/scrcpy/cache.go:51-77`、`sdriver/scrcpy/pruneVideoFrame.go:73-96`、`sdriver/dummy/driver.go:201-242`、`sdriver/linux/driver.go:176-246` 五份实现，已经开始分叉（scrcpy 去掉起始码，Linux 保留；H.265 类型集合不同）。
2. **起始码常量**：`cache.go:9` 的 `startCode`、`transferFrame.go:65` 注释、`pruneVideoFrame.go:24`、`linux/driver.go:250`、`dummy/driver.go:378`、`linuxRecorder/utils.go:109/126`；应统一到 `comm` 包。
3. **Android 键码映射**：`sdriver/linux/sendEvent.go:83-254` 与 `linuxRecorder/keyCodeMaps.go:58-179` 两套，X11/META 键已不一致。
4. **事件/控制常量**：`sdriver/events.go:14-61`、`sdriver/scrcpy/messages.go:3-59`、`linuxRecorder/events.go:5-9`、`linuxRecorder/keyCodeActions.go:6-39`；数字含义相同但分别定义，`TYPE_*` 与 `EVENT_TYPE_*` 容易混淆。
5. **`ConfigParamDescription`**：`sdriver/types.go:4-14` 与 `streamAgent/types.go:23-33` 完全重复。
6. **线性缓冲 + 读循环**：`sdriver/scrcpy/transferFrame.go:12-140` 与 `sdriver/linux/driver.go:128-283` 的 header/缓冲/NAL 处理是同一模式的两次实现。
7. **`startCode`/`PruneSEI` 的 4 字节假设**分散多处，任何一处改成 3 字节兼容都需要全改。
8. **注释掉的历史代码**：scrcpy 配置里的 app 列表、`transferFrame.go:65-71/128-131`、`interface.go:83`、`driver.go:20-36/474-475`、`agent.go:107-114`、`linux/driver.go:294-321`、`recorder.go:299-307` 等，增加阅读负担。

---

## 6. 验证建议（供修复后回归）

1. **协议单测**：用固定字节构造 12 字节帧头（config/keyframe/session/普通）、ACK/ UHID_OUTPUT/CLIPBOARD 设备消息，覆盖 `transferControlMsg`、`readScrcpyFrameHeader`、LinearBuffer 越界与回绕。
2. **竞态**：`go test -race ./sdriver/... ./streamAgent/...`，重点 `LastPPS/LastSPS/LastIDR/LastPTS/mediaMeta`、`abstractListener.closed`、`Agent.Start/Close`。
3. **生命周期**：真机 kill -9 scrcpy-server、拔 USB、暂停编码器（`adb shell kill -STOP`）验证 EOF/无帧/重建；本地模式 `ps -A | grep app_process` 检查 Close 后是否残留、`@scrcpy_00000000` 是否仍占用。
4. **多设备**：两台 Android 同时发起串流，验证端口/scid 是否冲突；本地与 host 混合场景。
5. **A/V**：`chrome://webrtc-internals` 观察 RTP 时间戳/RTCP SR；分别验证 `UseLocalTimestamp`/`AVSync` 四种组合；播放带声音视频测唇音同步。
6. **旋转**：旋转后立刻抓包/看日志，确认新 SPS 先于新 IDR 被缓存并使用；连续快速旋转 10 次。
7. **剪贴板**：设置剪贴板（sequence≠0）后立刻读设备剪贴板，确认 ACK 不影响后续 CLIPBOARD 消息；UHID 插拔/按键确认 UHID_OUTPUT。
8. **UHID 能力**：在无 `/dev/uhid` 或非 uhid 组的设备上点击虚拟鼠标，确认不再杀流或 UI 已禁用。
9. **WebRTC 写失败**：关闭一个订阅者的 PeerConnection，确认共享 agent 的视频 goroutine 不会退出（P2-15）。
10. **Linux**：验证 recorder 只监听 127.0.0.1、CleanUp 不删除真实用户 socket；多会话并存。

---

## 7. 最严重的 5 个问题（速查）

1. **P0-1** `streamAgent/eventParser.go:184`（`parseGetClipboardEvent`）：缺少 `len(raw) >= 2`，一个 1 字节的 `0x08` DataChannel 消息即可在 Pion 读 goroutine 中 panic，整个进程退出。
2. **P0-2** `sdriver/scrcpy/transferFrame.go:20/48` + `sdriver/scrcpy/driver.go:485`：无读超时/无帧监测，卡死后 `Alive()` 仍 true，永久黑屏无自愈。
3. **P1-1** `sdriver/scrcpy/transferFrame.go:145-169`：所有设备消息按 5 字节 header 解析，ACK_CLIPBOARD/UHID_OUTPUT 导致控制读循环永久阻塞（带非 0 sequence 的写剪贴板即触发）。
4. **P1-2** `sdriver/scrcpy/interface.go:94-111` + `local.go:220-230` + `adb.go:29-34`：Close 不保证杀掉 scrcpy 子进程/回收阻塞在 channel 上的 goroutine；固定 scid 使残留 server 令重连失败。
5. **P1-3** `sdriver/scrcpy/driver.go:80/113/170`：固定 `scid=00000000` + 固定主机端口 27183，第二台 Android 设备无法并发串流。

> 说明：P1-6（A/V 时钟不同源）、P1-7（UHID 能力误报）、P1-9（音频错误杀会话）与 P1-13（nil 配置/nil driver panic）同样是高优先级，但受篇幅限制未进入 Top5；修复时建议与上述 5 项一起排期。

---

## 附录 A：协议核对依据（反编译摘要）

- `com.genymobile.scrcpy.device.Streamer.writeFrameMeta`：`config ? 0x4000000000000000 : 0`，`keyFrame ? 0x2000000000000000 : 0`，随后 `putInt(size)`。
- `Streamer.writeSessionMeta`：先写 `0x80000000`（视频分支 `-2147483647` = `0x80000001`），再写 width、height；`writeVideoHeader`/`writeAudioHeader` 写 4 字节 codec id。
- `DesktopConnection.sendDeviceMeta`：64 字节固定长度、UTF-8 截断 63 字节、其余 0。
- `DesktopConnection.open(..., tunnelForward, control, video, audio, sendDummyByte)`：`tunnelForward` 分支 `LocalServerSocket` 先 accept video/audio/control，然后每条 socket 在 `sendDummyByte` 时 `write(0)`；非 tunnel 分支是 `connect(name)`，无 dummy 写。
- `ControlMessageReader`：KEYCODE 1+1+4+4+4；TOUCH 1+1+8+(4+4+2+2)+2+4+4；SCROLL 1+(4+4+2+2)+2+2+4；SET_CLIPBOARD 1+8+1+4+N；UHID_CREATE 1+2+2+2+(1+N)+(2+D)；UHID_INPUT 1+2+(2+N)；UHID_DESTROY 1+2。
- `DeviceMessageWriter`：CLIPBOARD 1+4+N；ACK_CLIPBOARD 1+8；UHID_OUTPUT 1+2+2+N。
- `Controller.resetVideo` → `CaptureControl.reset(4)`；`Controller.setClipboard` 在 `sequence != 0` 时发送 ACK。

## 附录 B：本次审计未覆盖/无法验证的点

- 未在真机运行，`app_process`/抽象 socket 的实际行为、`sh` 是否 exec、远端 scrcpy 进程是否残留，需要在 Android 16/KernelSU 环境复验。
- `linuxRecorder` 的 wf-recorder/ffmpeg 参数是否被对应版本接受，未实际启动验证。
- 工作树在审计期间被并发修改（`streamAgent/*.go`、`webservice/*`），本报告对 streamAgent 采用 15:06 快照；若后续修复已覆盖某条问题，请以代码为准并保留问题编号用于追踪。
