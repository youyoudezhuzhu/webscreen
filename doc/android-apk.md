# Android APK（Root 手机直接运行 WebScreen）

这个 fork 在**不改变 webscreen 原有实现**的前提下，增加了把它打包成 APK、
在**已 Root 的 Android 手机上直接运行 webscreen 服务**的能力。

原来的用法是「PC 上跑 webscreen + 用 adb 驱动一台 Android 设备」。现在多了一种用法：

```
已 Root 的 Android 手机
        │  安装 WebScreen.apk
        ▼
打开 App → 授予 Root → 点「启动 WebScreen」
        │
        ▼
手机自己运行 webscreen（监听 0.0.0.0:8079）
        │
        ▼
同一局域网里 PC 浏览器访问 http://手机IP:8079
```

不需要 Termux、不需要 adb、不需要在 PC 上装任何东西。

## 原理（为什么不用 adb 也能跑）

webscreen 的投屏核心是 scrcpy-server：它是一个 Java jar，由 `app_process` 在设备上
拉起，再通过 socket 把 H.264/H.265、Opus、控制通道交给 webscreen。

- **原来（主机模式）**：`adb push` jar → `adb reverse` 建隧道 → `adb shell app_process ...`
  启动 server，webscreen 在本机监听 TCP 端口接收 3 条连接。
- **现在（本机模式，`-local-root`）**：webscreen 自己在手机上以 root 运行，于是

  1. 把内嵌的 scrcpy-server 写到 `/data/local/tmp/webscreen/scrcpy-server`；
  2. 用 `/system/bin/sh -c "CLASSPATH=... app_process64 / com.genymobile.scrcpy.Server ..."`
     在本机启动 server，并加 `tunnel_forward=true`（让 server 自己创建 abstract unix socket）
     与 `send_dummy_byte=false`（保持与主机模式一致的流格式）；
  3. webscreen 直接连 `@scrcpy_<scid>` abstract socket（视频/音频/控制各一条）。

  其余全部复用原实现：WebRTC、音频、鼠标、键盘、触摸、剪贴板、UHID、PIN 认证、
  Web UI 一个字都没改。

设备列表里会多出一台「本机」设备（用 `ro.product.model` 命名），选中它即可开始投屏。

## 构建 APK

推荐用 GitHub Actions 云端构建（不需要本地装 Android SDK）：

```
仓库 → Actions → Build APK → Run workflow
```

跑完之后在 **Actions → 该次运行 → Artifacts → `WebScreen-debug`** 下载
`WebScreen-debug.apk`。

workflow 文件：`.github/workflows/build.yml`，触发条件 `push` / `pull_request` /
`workflow_dispatch`（手动）。它依次执行：

1. `GOOS=android GOARCH=arm64 make ci` 构建 webscreen 本机二进制；
2. 把它作为 `app/src/main/jniLibs/arm64-v8a/libwebscreen.so` 放进 APK
   （保留 `lib*.so` 命名是为了让 Android 安装时把它释放到
   `nativeLibraryDir`，并通过 `packaging.jniLibs.useLegacyPackaging = true`
   让它以真实文件存在，这样才能 `cp` 到 `/data/local/tmp` 再执行）；
3. 安装 JDK 17、Android SDK 34 / build-tools 34.0.0；
4. 从 `ci/signing/webscreen.p12.b64` 还原固定测试签名密钥（可用 CI Secret 替换）；
5. `./gradlew assembleDebug` 出包，并检查 APK 里确实含 `lib/arm64-v8a/libwebscreen.so`；
6. 上传 artifact `WebScreen-debug`。

本地构建（可选）：

```bash
# 1. 编译 android/arm64 二进制
GOOS=android GOARCH=arm64 CGO_ENABLED=0 make ci DIST_DIR=dist SUFFIX="-android-arm64"
# 2. 放进 jniLibs
mkdir -p app/src/main/jniLibs/arm64-v8a
cp dist/webscreen-android-arm64 app/src/main/jniLibs/arm64-v8a/libwebscreen.so
# 3. 出包
./gradlew assembleDebug
```

## 安装 / 使用

1. 安装 `WebScreen-debug.apk`（arm64 设备）。
2. 打开 App，第一次会请求 Root 授权：**在 Magisk / KernelSU / APatch 的弹窗里点「允许」**。
   App 用 `su -c id` 检测，只有拿到 uid=0 才会启用「启动」；
   没有 Root（或还没批准）时首页明确显示「未获得 Root 权限」，可点「重新检测」。
   注意：部分 root 管理器把新应用默认设为「静默拒绝」，此时不会弹窗，
   需要在管理器里手动找到 WebScreen 并允许（允许后 App 会自动检测到，无需重启）。
3. 进入「设置」页（右上角齿轮）配置：端口（1024–65535）、6 位 PIN、开机自动启动。
   **PIN 留空 = 无认证模式**：启动时会显式传 `-no-auth`，首页与设置页都会显示
   「无认证模式」风险提示——局域网内任何能访问该端口的人都能查看并控制这台手机。
4. 回到首页点「启动」。状态会显示 `启动中 → 运行中`：这是用 Go 进程退出码 +
   `http://127.0.0.1:<port>/healthz` 判定出来的真实状态，不是猜 PID。
   运行后首页显示 `http://手机IP:8079`，可「复制地址」或「打开控制台」。
5. 手机和 PC 连同一个局域网，PC 浏览器打开该地址即可：选设备列表里的「本机」→ 开始投屏。

服务跑在前台 Service 里：关掉 Activity 或关掉浏览器都不会停。前台服务类型按
`connectedDevice → specialUse → mediaPlayback → 清单默认类型` 的顺序申请
（targetSdk 34；`connectedDevice` 需要 `FOREGROUND_SERVICE_CONNECTED_DEVICE` 权限），
任何启动路径（首页按钮 / 开机广播 / 系统重启）都会在 5 秒内调用 `startForeground()`；
若所有类型都被系统拒绝，会安全降级（停止服务并记录错误），**不会再因为
`RemoteServiceException: did not then call Service.startForeground()` 崩溃**。
Android 13+ 会请求通知权限；「熄屏后是否继续收流」仍取决于 ROM 的省电策略
（本改动未在真机验证，见文末）。

## 服务状态机、健康检查与自动恢复

Go 服务端从 1.4.0 起提供 `GET /healthz`（无需认证），返回
`{"status":"ok|degraded|error","state":"RUNNING|...","version":"1.4.0",...}`，
健康时 HTTP 200、异常时 503。APK 不再用「进程内布尔值 + 每 2 秒扫 `/proc` +
偶尔 `su pgrep`」三套互相矛盾的判据，而是由 `WebScreenService` 维护唯一状态机：

| 状态 | 含义 | 进入条件 |
|---|---|---|
| `STOPPED` | 未运行 | 用户停止 / 从未启动 |
| `STARTING` | 正在启动，等待健康检查 | 已拉起 Go 进程，`/healthz` 尚未就绪（45 秒宽限） |
| `RUNNING` | 运行且健康 | `/healthz` 返回 200 且 `state=RUNNING` |
| `DEGRADED` | 进程存活但服务不健康 | `/healthz` 返回 `degraded`/503/不可达，但进程没退出 |
| `RECOVERING` | 异常退出，按指数退避自动重启 | 进程退出后（最多 3 次） |
| `STOPPING` | 正在停止 | 用户停止 / 重启，等待端口释放 |
| `ERROR` | 启动失败或多次重启仍失败 | 需要人工处理，界面给出原因 |

配套机制：

- **异常自动恢复**：Go 进程意外退出后按 **2s → 4s → 8s** 退避重启，最多 3 次；
  仍失败则进入 `ERROR` 并在首页/通知中明确提示。手动停止、首次启动失败、
  进程稳定运行超过 60 秒（计数清零）都不会触发崩溃循环刷屏；重启有防抖，
  同一时刻只会有一个重启任务。
- **接管已有实例**：如果 App 进程被杀但 root 起的 Go 进程还活着（或由开机自启
  启动），再次打开 App / 点启动时会先探测 `/healthz`，直接接管状态监控，
  而不是再起一个实例去抢端口。
- **停止有闭环**：停止时先 `destroy()` 再清理 scrcpy/webscreen 残留进程，
  最后探测端口释放（最多 6 秒），失败会写进状态详情。
- **UI 只订阅**：首页/日志页只读 `ServerState`，不做任何 `/proc`、`pgrep` 或
  PID 推断。连接数来自已认证的 `GET /api/status`（设置 PIN 时自动用
  `/api/unlock` 换取 token）。

## 设置 / 日志 / 诊断导出

- **首页**：运行状态（含阶段说明、运行时长、服务端版本、实际前台服务类型）、
  Root 状态、访问地址与端口、启动/停止/重启、打开 Web 控制台、当前连接数与
  在线设备数、无认证风险提示、最近错误、日志入口。
- **设置页**（独立页面）：端口校验、PIN（启用/修改/清空，修改后提示可立即重启）、
  开机自动启动、通知权限状态、实际前台服务类型、App/服务端版本与机型、
  导出诊断报告。
- **日志页**（独立页面）：最近 1000 行带时间戳的内存日志，支持自动滚动、清空、
  导出/分享。
- **诊断导出**：把当前状态机字段、`/healthz` 字段、配置摘要（端口/PIN 是否启用/
  自启/地址列表）、机型与最近日志写入
  `Android/data/com.webscreen.app/files/diagnostics/webscreen-diagnostics-<时间>.txt`，
  同时拉起系统分享面板，便于用户直接发回排障报告（PIN 不会被写进报告）。


## 已修复的三个上游 bug（真机日志定位）

这三个都是**上游 webscreen/scrcpy 交互本身就有的问题**（在 PC + adb 的用法下同样会出现），
本 fork 修掉了它们：

### 1. 点 HID 输入后整个流卡死

日志（手机侧 scrcpy server）：

```
[server] ERROR: Controller error
java.io.IOException: android.system.ErrnoException: open failed: EACCES (Permission denied)
        at com.genymobile.scrcpy.control.UhidManager.open(UhidManager.java:84)
→ 之后：Control connection read error: EOF / Failed to read scrcpy frame header: EOF
       / [scrcpy] local scrcpy server exited / write: broken pipe
```

机制：UHID（虚拟鼠标/键盘/手柄）要在设备上打开 `/dev/uhid`（`0660 uhid:uhid`）。
scrcpy server 启动后会把自己 `setuid(2000)`（shell），但**保留启动者的补充组**；
本机模式下启动者是我们以 root 运行的 webscreen（组只有 `0`），于是既不是 owner 也不在 `uhid` 组 →
EACCES → **Controller 线程抛致命异常 → scrcpy 整个进程退出 → 视频永久定格**。

修复：本机模式启动 scrcpy server 时显式带上 `uhid` 组（读 `/dev/uhid` 的 gid，回退 `AID_UHID=3011`），
真机验证 `Groups: 0 3011`，点 UHID Mouse 后帧数持续增长（不再冻结）。

> 注：adb（PC 用法）路径下 `adb shell` 本身就在 `uhid` 组里，所以通常不会踩这个权限问题；
> 但若设备/内核缺少 uhid 支持导致打开失败，上游同样会「一个 UHID 错误杀掉整个会话」。

### 2. 会话一旦死掉就再也连不上（改设置后表现最明显）

日志里 `starting local scrcpy server` 只出现 2 次，而 `Received connection driver config` 出现 4 次：
第一次会话死后，后续每次「连接/改设置后重连」都**复用了缓存里那个已死的 Agent**，
于是只有 `write: broken pipe`，再也出不了画面，必须重启 webscreen 服务。

机制：`ensureAgent()` 只在 `broadcaster.Agent == nil` 时新建 Agent，
既不检查旧 session 是否还活着，也不管驱动配置是否变了（所以改码率/编码器也不会生效）。

修复：驱动增加 `Alive()`（scrcpy server 退出、视频/音频/控制任一通道 EOF 即标记死亡），
`ensureAgent()` 在「Agent 已死」或「驱动配置变化」时丢弃旧 Agent 并重建；
同时给浏览器发一条提示消息。真机验证：外部杀掉 scrcpy server 后点「重连」，
日志出现 `[webrtc] rebuilding agent ... alive=false`，新 server 起来后画面立即恢复。

### 3. 改视频编码器后永久无法串流（选 H265 报 `UNABLE TO ...`）

两个独立原因，都修了：

**(a) 缓存的轨道带着旧编码器。** `NewSubscriber()` 把轨道按设备 ID 缓存在
`manager.broadcasters[deviceIdentifier]` 里，只在第一次连接时用当时的编码器创建
（`createAVTrack(videoMimeType, ...)`），此后永不失效：

```
NewSubscriber: broadcaster, exists := manager.broadcasters[deviceIdentifier]
               if !exists { createAVTrack(videoMimeType, ...); cache it }
               peerConnection.AddTrack(broadcaster.VideoTrack)   // ← 旧编码器的轨道
```

一次 H265 尝试会把 **H265 轨道**缓存下来（即使协商失败也不清理），之后改回 H264 时媒体引擎
只有 H264，却仍把那条 H265 轨道交给 PeerConnection：

```
Set Local Description failed: unable to start track, codec is not supported by remote
```

→ 必须重启 webscreen 才能恢复。修复：给 broadcaster 记下轨道创建时的编码器
（`CodecKey`），编码器变化时重建轨道。验证日志：

```
[webrtc] codec changed for android_GM1911_127.0.0.1_0: video/H265+audio/opus -> video/H264+audio/opus, recreating tracks
```

**(b) Chrome/Chromium 的 WebRTC 不支持 H.265。** 浏览器 SDP offer 里没有 H265/HEVC，
而服务端按配置只注册了 H265 → 媒体段无法生成：

```
Create Answer failed: unable to populate media section, RTPSender created with no codecs
```

这不是能靠改 scrcpy 解决的（浏览器根本不提供该解码器，H.265 目前只有 Safari 等支持）。
修复：`handleScreenWS` 检查浏览器的 offer，若没提供 H265 就**本次自动回退到 H264**，
并通过数据通道弹一条提示（`Agent.Notify` → 浏览器 toast）。真机验证：H264/H265 连续切换
5 次全部正常出画面，选 H265 时弹出「此浏览器不支持 H.265…已改用 H.264」。

## 端口

APK 默认使用 **8079**（原程序命令行默认是 8081，APK 启动时显式传 `-port 8079`），
并监听 `0.0.0.0`，局域网内其它设备可以访问。端口可在「设置」页修改（校验范围
1024–65535），保存后提示是否立即重启服务生效；若端口已被残留进程占用，
首页错误卡片与日志会给出原因。

## PIN 与无认证模式

- 设置 6 位 PIN 时：APK 通过环境变量 `webscreen_pin` 把 PIN 传给 Go 进程
  （避免出现在 `ps` 可见的命令行里），数据目录为
  `/data/local/tmp/webscreen`（通过 `webscreen_datadir` 传入）。
- PIN 留空时：APK **显式**传 `-no-auth`。`main.go` 不再把空 PIN 静默当成
  「无认证」——不传 `-pin`/`-no-auth` 时它会生成并持久化一个随机 PIN。
  因此「关闭认证」永远是用户在设置页做出的显式选择，并在首页/设置页持续警示。

## 已验证 / 未验证

### 历史版本（1.2.x）真机已验证

已在真机验证（OnePlus 7 Pro，Android 16，KernelSU-Next root，arm64）：

- 云端 Actions 构建 APK 成功，产物 `WebScreen-debug.apk`（arm64，含 `lib/arm64-v8a/libwebscreen.so`）；
- APK 可安装、可启动，控制页正常显示 Root 状态 / 端口 / 访问地址 / PIN / 开机自启 / 运行日志；
- `-local-root` 模式下 app_process 成功拉起 scrcpy-server；
- **端到端投屏打通**：手机以 root 运行 webscreen 后，PC 浏览器访问
  `http://手机IP:8079` → 选「本机」设备 → 实时看到手机屏幕（1440×3120 的 H.264，
  `readyState=4` 且帧数持续增长），右侧控制按钮（音量/电源/返回/主页/多任务）齐全；
- 设备列表显示真实机型名（本地 getprop）；编码器下拉来自本机 `media_codecs*.xml`
  （c2.qti.avc.encoder 等），不再依赖 adb。

以上验证对应 **1.2.x 版界面与服务实现**（单页 ScrollView、旧前台服务逻辑）。
1.4.0 的界面/状态机/前台服务改造是重写后的代码，**没有在真机上复验**（见下）。

### 1.4.0 本次改动：仅静态/构建验证，未真机验证

以下项目本次只做了代码审查与 `./gradlew assembleDebug` 构建验证，
**没有安装到真机运行**（构建环境虽有 USB 连接的 Samsung SM-F731U / Android 16，
但那不是本项目的设备，未做安装等破坏性操作）：

- Android 15/16 上开机自启（`BOOT_COMPLETED` → `startForegroundService` →
  5 秒内 `startForeground`）的实际可用性；
- 前台服务类型 `connectedDevice` 是否被 ROM 接受（以及 specialUse/mediaPlayback
  兜底顺序的实际表现）；熄屏/后台保活是否生效；
- `/healthz` 状态机在真机上的 STARTING→RUNNING 时序（Go 服务在 root 下启动耗时）；
- 异常退出后的指数退避自动重启、接管已有实例、停止后端口释放的真实表现；
- 新首页/设置页/日志页的视觉与交互（Material 3 深色主题）在真机上的观感；
- `/api/status` 连接数在设置 PIN 时通过 `/api/unlock` 取 token 的真实链路。

### 其它已知限制

- 浏览器端 Audio / 鼠标 / 键盘 / 触摸 / 剪贴板 未逐项实测（视频通路已通）；
- 「App 内点启动 → 服务跑起来」这一步在**本机 KernelSU 默认静默拒绝新应用**的策略下
  需要先在管理器里允许本应用（App 侧代码路径与真机 su 调用均已确认可达内核钩子）；
- 仅 arm64-v8a；未做 armeabi-v7a / x86_64；
- 未 Root 设备不支持（也不打算支持）。

## 许可

- webscreen 本体：**AGPL-3.0**（见 `LICENSE`，版权归原作者 Hiroi）。
- scrcpy-server（内嵌，`sdriver/scrcpy/bin/`）：**Apache-2.0**
  （见 `sdriver/scrcpy/bin/LICENSE`）。
- WebRTC 使用 Pion（BSD-3-Clause）等依赖，许可随各自模块。
- APK 只是把上述组件打包在同一进程/同一安装包里，各组件许可与版权声明均原样保留。

`ci/signing/webscreen.p12.b64` 是**仅供测试的固定签名密钥**（口令 `webscreen`），
目的是让连续多次 CI 构建出来的 APK 能互相覆盖安装；它不是发布密钥，请勿用于正式分发。
