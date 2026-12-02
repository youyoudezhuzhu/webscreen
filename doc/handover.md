# WebScreen 交接文档

> **对应版本：1.4.15**（最后更新 2026-12-02）
> 面向接手维护的人：读完这份文档应当能独立构建、部署、排障和继续迭代。

---

## 1. 这是什么

WebScreen 是一个**自托管的 Android 投屏 + 远程控制服务**：在浏览器里看手机画面、用鼠标/键盘/触摸操作手机。
本仓库是 [huonwe/webscreen](https://github.com/huonwe/webscreen) 的增强分支（**保留上游全部功能**），
协议为 **AGPL-3.0**，Android 侧基于 [scrcpy](https://github.com/Genymobile/scrcpy)（内嵌 patched server 5.0.1）。

两种部署形态，共用同一份 Go 后端与前端：

| 形态 | 适用场景 | 连接方式 |
| --- | --- | --- |
| **fnOS FPK**（主力） | 飞牛 NAS 常驻运行，NAS 当投屏服务器 | NAS 通过 USB 有线 ADB / Wi-Fi ADB 连手机 |
| **Android APK** | 已 root 的手机自托管，不依赖电脑/NAS | 本机起服务，本机采集（可选 root 特权采集） |

当前线上实例：**NAS 本机安装的 FPK，端口 8079，版本 1.4.14**（`/healthz` 可查）。
仓库已发布 1.4.15，NAS 实例待升级。

---

## 2. 5 分钟上手

### 环境依赖

| 依赖 | 用途 | 备注 |
| --- | --- | --- |
| Go ≥ 1.21 | 后端 | `go build ./...`、`go test ./...` |
| Android SDK / JDK 17 | 仅构建 APK | `ANDROID_HOME=/opt/android-sdk` |
| fnpack 1.2.3 | 仅构建 FPK | 已内置 `fnpack/fnpack-1.2.3-linux-amd64` |
| Chrome/Edge | 验证前端 | WebCodecs 需要安全上下文（HTTPS/localhost） |

### 本地跑起来

```bash
# 前端是原生 JS，无需构建；后端直接跑
go run . -host 127.0.0.1 -port 8081 -no-auth
# 浏览器打开 http://127.0.0.1:8081
```

> `-no-auth` 仅用于本机调试；正式部署请用 PIN 或 fnOS 网关认证。

### 跑测试

```bash
go test ./...                     # 单元/集成测试（97 个测试函数，15 个 _test.go）
scripts/check-frontend-bindings.sh   # 前端 cacheDom/HTML id 绑定一致性
scripts/check-scrcpy-patch.sh        # 内嵌 scrcpy server 补丁可复现性
scripts/test-all.sh                  # 一键全量
```

真机 E2E（可选，需设备）：

```bash
WEBScreen_E2E_DEVICE=<adb-serial> go test ./test/ -v
```

### 构建产物

```bash
# FPK（飞牛）
bash scripts/build-fpk.sh            # → fnpack/webscreen.fpk
# 版本号必须同时改 4 处（见 §5.1）

# APK（Android）
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w -checklinkname=0" -o dist/webscreen-android-arm64 .
cp dist/webscreen-android-arm64 app/src/main/jniLibs/arm64-v8a/libwebscreen.so
./gradlew assembleDebug
# → app/build/outputs/apk/debug/app-debug.apk
```

---

## 3. 架构总览

```
浏览器 (public/)
  ├─ console.js     设备中心 / 诊断 / 设置（SPA，hash 路由）
  ├─ screen.js      投屏工作台：悬浮菜单、全屏、触摸/按键、缩放、HUD
  ├─ session.js     会话状态机 + 传输选择（WebRTC / WebSocket 媒体）
  ├─ wsplayer.js    WebCodecs 解码（H.264 video + Opus audio）
  ├─ protocol.js    控制通道抽象（DataChannel 或 WS）、UHID 报文
  ├─ capabilities/  键盘/鼠标/手柄/音量/剪贴板/文件（按需加载）
  └─ core.js        WS.url/WS.api（网关前缀）、tap guard、combo、i18n、toast
        │
        │ HTTP + WebSocket（/screen/ws 信令 & 媒体、/api/*、/files/*）
        ▼
Go 后端
  ├─ main.go            进程入口：-host -port -pin -no-auth -gateway-socket -gateway-prefix
  ├─ webservice/        gin 路由、认证(PIN/JWT)、设备管理、会话、网关、文件、诊断
  │    ├─ handleScreen.go / handleScreenWSMedia.go   两种媒体通道入口
  │    ├─ webRTCManager.go / webSocketManager.go     订阅者与广播
  │    └─ allowedOrigin（CSRF/跨站 WS 校验）
  ├─ streamAgent/       会话生命周期：驱动启动、视频/音频管道、能力、控制权
  └─ sdriver/           设备驱动抽象；scrcpy/ 含内嵌 patched scrcpy-server 5.0.1
```

### 两条媒体通道（重要）

| | WebRTC | WebSocket 媒体 |
| --- | --- | --- |
| 传输 | UDP（可直连/打洞） | WSS/TCP，走 HTTP 隧道 |
| 浏览器解码 | 原生/硬件 | **WebCodecs**（需安全上下文 HTTPS/localhost） |
| 延迟 | 最低 | 较高（TCP 队头阻塞） |
| 音频 | 原生音轨 | Opus + AudioContext，**按配置缓冲** |
| 适用 | 局域网直连 | fnOS 统一网关 / FN Connect 远程 |

选择逻辑在 `public/static/session.js`：

- **始终先试 WebRTC**；`auto` 模式下失败后自动回退 WebSocket 媒体；
- 网关（`/app/webscreen` 前缀）访问 + HTTPS + 浏览器支持 WebCodecs 时回退可用；
- 明文 HTTP 局域网无 WebCodecs → 只能 WebRTC（所以局域网不要再强行走 WS）。

WS 媒体二进制帧格式（`doc/api.md` 有完整契约）：

| 帧头 | 方向 | 含义 |
| --- | --- | --- |
| `0x00` | 服务端→浏览器 | Annex-B H.264 视频 |
| `0x01` | 服务端→浏览器 | 控制反馈（剪贴板/文本），负载即 DataChannel 原始负载 |
| `0x02` | 服务端→浏览器 | Opus 音频（首包 OpusHead 作为解码器 description） |
| `0x63` | 浏览器→服务端 | 请求关键帧 |

**每个 WS 订阅者只有一个写协程**（`webSocketManager.go` 的 `WSSubscriber.writeLoop`）。
视频/音频/反馈/JSON 应答全部入队，绝不直接 `conn.WriteMessage` —— 见 §7 的崩溃案例。

---

## 4. 目录结构（关键文件）

| 路径 | 说明 |
| --- | --- |
| `main.go` | 进程入口、flag、启动 HTTP/网关监听 |
| `webservice/` | 后端主体（路由、认证、会话、设备、文件、网关、诊断） |
| `streamAgent/` | 会话：驱动启动、视频/音频管道、能力上报、控制权租约 |
| `sdriver/scrcpy/` | scrcpy 驱动；`bin/scrcpy-server-v5.0.1` 为内嵌补丁版 |
| `sdriver/scrcpy/patch/root-secure-capture.patch` | Root 特权采集补丁（可复现构建） |
| `public/` | 前端（`screen.html` / `console.html` / `static/*.js` / `static/app.css`） |
| `fnpack/` | FPK 打包目录：`manifest`、`app/.version`、`app/ui/config`、`cmd/main` 生命周期脚本 |
| `app/` | Android APK（Kotlin + 内嵌 Go 二进制 `jniLibs/arm64-v8a/libwebscreen.so`） |
| `test/` | 浏览器无关的端到端测试（真 WebRTC + 真设备） |
| `doc/` | 文档：`api.md`、`fnos-fpk.md`、`android-apk.md`、`test-matrix.md`、`dev/`、`audit/` |
| `scripts/` | 构建与校验脚本 |
| `dist/` | 本地产物目录（**已 gitignore**，不入库） |

---

## 5. 部署与运维

### 5.1 fnOS FPK

**版本号要同时改 4 处**，否则 `/healthz`、应用中心、APK 会不一致：

1. `fnpack/manifest` → `version`
2. `fnpack/app/.version`
3. `app/build.gradle.kts` → `versionName`
4. `webservice/health.go` → `AppVersion`

打包：`bash scripts/build-fpk.sh` → `fnpack/webscreen.fpk`

**运行路径**（fnOS 约定）：

| 用途 | 路径 |
| --- | --- |
| 程序目录 | `/vol1/@appcenter/webscreen`（符号链接 `/var/apps/webscreen`） |
| 数据目录 | `/vol1/@appdata/webscreen` |
| 日志 | `/vol1/@appdata/webscreen/webscreen.log` |
| 家目录 | `/vol1/@apphome/webscreen` |
| 网关 socket | `/vol1/@appcenter/webscreen/webscreen.sock` |

**生命周期**：`fnpack/cmd/` 下是 fnOS 标准的 9 个回调脚本（install/upgrade/config/uninstall 的 init+callback，
外加 `main`）。其中 `cmd/main` 支持 `start` / `stop` / `status` / `health` 四个动作，应用中心通过它拉起服务：

```bash
TRIM_APPDEST=/vol1/@appcenter/webscreen \
TRIM_PKGVAR=/vol1/@appdata/webscreen \
TRIM_PKGHOME=/vol1/@apphome/webscreen \
webscreen_port=8079 \
bash /var/apps/webscreen/cmd/main start|stop|status
```

**升级**：应用中心安装新 `.fpk`。
若报 **10236**（已安装冲突）：先在应用中心卸载并勾选「保留数据」，再安装。

**热更新（不重装 FPK，现场救急用）**：

```bash
APP=/vol1/@appcenter/webscreen; VAR=/vol1/@appdata/webscreen; HOMEA=/vol1/@apphome/webscreen
cp -a "$APP/bin/webscreen" "$VAR/webscreen-<旧版本>.bak"      # 先备份
export TRIM_APPDEST="$APP" TRIM_PKGVAR="$VAR" TRIM_PKGHOME="$HOMEA" webscreen_port=8079
bash /var/apps/webscreen/cmd/main stop
# 解包新 FPK 里的二进制
mkdir -p /tmp/x && tar xzOf new.fpk app.tgz | tar xzf - -C /tmp/x
cp -f /tmp/x/bin/webscreen "$APP/bin/webscreen" && chmod +x "$APP/bin/webscreen"
bash /var/apps/webscreen/cmd/main start
curl -s http://127.0.0.1:8079/healthz        # 确认版本 + state=RUNNING
```

**回滚**：停服务 → `cp $VAR/webscreen-<版本>.bak $APP/bin/webscreen` → 启动。
现存备份：`webscreen-1.4.6.bak` … `webscreen-1.4.13.bak`。

### 5.2 统一网关（FN Connect 远程访问的关键）

fnOS 的统一网关把 `/app/<appname>` 转发给应用的 Unix socket：

- `fnpack/app/ui/config`：`gatewayPrefix=/app/webscreen`、`gatewaySocket=webscreen.sock`、`url=/app/webscreen`、`protocol=""`
- `cmd/main`：导出 `WEBScreen_GATEWAY_SOCKET=$TRIM_APPDEST/webscreen.sock`、`WEBScreen_GATEWAY_PREFIX=/app/webscreen`
- `main.go`：`-gateway-socket`（env `WEBScreen_GATEWAY_SOCKET`）、`-gateway-prefix`（默认 `/app/webscreen`）

三个坑（都已处理，改动时别退回去）：

1. **网关不剥前缀**：所有路由必须挂在 prefix 下，前端用 `<base href>` + `WS.json`→`WS.url()` 前缀化；
   后端 `baseFor(c)` 给 cookie path / 重定向加前缀。
2. **网关把 Host 改写成 `localhost`**：Origin 校验必须放行「网关认证 + 同源」的请求
   （`allowedOrigin`：socket 监听注入 `X-WS-Gateway=1`，网关带 `X-Trim-Userid`；
   `Sec-Fetch-Site` 同源，或字段缺失但 https/私网地址）。
   **否则远程信令 WS 会 403**。
3. **只信任 socket 监听**：TCP 监听会剥离 `X-WS-Gateway`/`X-Trim-Userid`，防止客户端伪造绕过 Origin 校验。

### 5.3 Android APK

- Go 服务端交叉编译成 arm64 动态库，作为 `libwebserver.so` 打进 `jniLibs`；
- `MainActivity` 启动前台服务运行内置二进制，WebView 打开本机页面；
- Root 可用时可选特权采集（`RootShell`），否则标准采集；
- 签名/发布流程见 `doc/android-apk.md`。

### 5.4 Docker（可选）

仓库带 `docker-compose.yml` + `docker/`，上游用法；`network_mode: host` 时 WebRTC 最省事。

---

## 6. 配置说明

### 传输方式（设置页 与 投屏页「高级」抽屉共用一个配置）

| 值 | 名称 | 行 为 |
| --- | --- | --- |
| `auto`（默认） | 自动（推荐） | 局域网：音画同链路低延迟（WebRTC，音频缓冲 ~50ms）；FN Connect：画面优先（失败回退 WS，音频缓冲 350ms） |
| `linked` | 同链路（略延迟） | 音画同一通道，音频缓冲 250ms |
| `split` | 分离（画面优先） | 画面最低延迟，音频单独缓冲 350ms |
| `noaudio` | 无音频（最低延迟） | 只传视频，服务端 `audio=false` |

所有模式**都先试 WebRTC**，失败自动回退 WebSocket 媒体（网关场景回退超时约 8 秒）。
修改后**重新连接投屏**才生效（配置按浏览器 localStorage 保存，`webscreen_settings`）。

### 采集模式（`capture_mode`）

| 值 | 说明 |
| --- | --- |
| `auto`（默认） | 设备支持 `su 1000` 时自动特权采集，否则标准模式 |
| `standard` | scrcpy 以 shell 身份采集（兼容性最好） |
| `root` | 强制特权采集（`su 1000` + secure virtual display），可采 FLAG_SECURE 页面；**UHID 不可用** |

Root 特权采集需要 KernelSU / Magisk / APatch 给 ADB 授权 root，用系统 uid 1000 运行采集进程；
不同 ROM 不保证可用，失败自动回退。

### 服务参数

`-host`（默认 0.0.0.0）、`-port`（默认 8081，FPK 用 8079）、`-pin`、`-no-auth`、`-logfile`、
`-local-root`、`-gateway-socket`、`-gateway-prefix`、`-version`。

---

## 7. 排障手册（按症状，均为真实踩过的坑）

| 症状 | 根因 | 处理 |
| --- | --- | --- |
| **服务反复卡死/重启** | 视频/音频/反馈 goroutine 并发写同一 WS → `panic: concurrent write to websocket connection`（1.4.9~1.4.13） | 1.4.14 已修：每订阅者单写协程 + 队列；日志查 `grep -c panic` |
| 单个会话出现**两个 scrcpy**、`Video capture reset` 每 8 秒循环 | `ensureAgent` 在 `Alive()==false`（启动中）时误重建 → 双采集抢同一虚拟屏 | 1.4.14 已修：`AgentSince` + 12s 启动宽限期 |
| FN Connect 远程**无画面**、日志 `403`/`origin host does not match Host` | 网关改写 Host=localhost，Origin 是公网域名 | 1.4.7 已修 `allowedOrigin` 网关规则；确认请求来自 socket 监听 |
| 远程画面出来但**没声音** | WS 媒体早期不带音频 | 1.4.9+ 有 `0x02` Opus 帧；检查浏览器 `AudioDecoder` 支持与自动播放策略 |
| 手机**点不开悬浮菜单 / 全屏退不出** | 触摸点按后浏览器补发 click，命中刚展开的菜单按钮 | 1.4.12 已修：吞掉该次补发 click |
| 全屏下「高级」抽屉、虚拟键盘**不显示** | 节点在 `.wb` 之外，浏览器全屏只渲染全屏元素内部 | 1.4.10 已修：移入 `#wb` 内并提高 z-index |
| 全屏出现**空白菜单框** | 关闭态菜单被 `fs-controls-visible` 强制显示 | 1.4.11 已修：仅 `is-open` 可见 |
| **局域网/HTTP 提示 WebCodecs 不可用** | WS 媒体需要安全上下文 | 局域网自动走 WebRTC；WS 仅用于 HTTPS 网关 |
| 黑屏但**连接成功**、按钮可见 | 页面是 FLAG_SECURE（锁屏/银行/DRM） | 用 Root 特权采集（`capture_mode=root/auto`） |
| 触摸**坐标偏移**（尤其 Root/虚拟显示） | 视频尺寸与设备尺寸映射缺失 | 1.4.4 已修；新增采集模式时注意保留 `vdListener.onNewVirtualDisplay` |
| 安装 FPK 报 **10236** | 已安装冲突 | 应用中心卸载（保留数据）后重装 |
| `adb` 显示 **unauthorized / 设备重枚举** | 服务与手工 adb 的 `HOME` 不一致，密钥不同 | 统一 `HOME=/root adb kill-server && HOME=/root adb start-server`，手机重新授权 |
| 远程 WS 连接被 **403** | Origin 校验（见 §5.2） | 确认网关 socket 路径与 `X-WS-Gateway`；看 `[ws] rejected WebSocket upgrade` 日志 |
| 页面加载但**接口 404** | 网关前缀未加 | 前端必须用 `WS.url()`；后端 `baseFor` |

日志位置：`/vol1/@appdata/webscreen/webscreen.log`（应用日志）；
scrcpy server 日志混在其中（`[server] INFO/WARN`）。

---

## 8. 已知限制

1. **Root 特权采集模式下 UHID 不可用**（scrcpy server 以 uid 1000 运行，打不开 `/dev/uhid`）。
   虚拟键盘自动降级为「按键注入」：字母/数字/回车/方向键可用，**组合键受限**；鼠标手柄等 UHID 功能不可用。
2. **WebSocket 媒体依赖 WebCodecs**，必须在安全上下文（HTTPS 或 localhost）；明文 HTTP 局域网只能用 WebRTC。
3. **WS 音频有缓冲**（250/350ms），不是严格音画同步；WebRTC 路径音画同步更好。
4. 单设备最多 **4 个**并发客户端（`MAX_CLIENTS_PER_DEVICE = 4`），超出会顶替旧订阅者。
5. `-no-auth` 模式任何人可访问并控制设备，务必只在受信网络短时使用。
6. 不同 ROM 的 Root/虚拟显示行为差异大，`capture_mode=auto` 失败会回退标准模式（可能采不到 FLAG_SECURE）。
7. Android 15/16 对前台服务与后台启动限制较多，APK 形态需要保持前台服务通知。

---

## 9. 测试体系

- **单元/集成**：`go test ./...`（97 个测试函数，15 个测试文件），覆盖 Origin 校验、网关路由/前缀、
  WS 媒体帧路由、采集模式、API 契约、JWT、前端绑定一致性等。
- **并发回归**：`webservice/ws_concurrent_test.go` —— 视频×2 + 音频 + JSON 同时广播到多订阅者，
  专门防 1.4.14 修掉的 `concurrent write` panic 回归；以及队列满不阻塞。
- **前端绑定检查**：`scripts/check-frontend-bindings.sh`（`cacheDom` 引用的 id 必须存在于 HTML）。
- **可复现 scrcpy**：`scripts/check-scrcpy-patch.sh`（补丁 + 二进制 sha 一致）。
- **真机 E2E**：`test/e2e_webrtc_test.go`，需 `WEBScreen_E2E_DEVICE`，CI 无设备时自动跳过（不伪造通过）。
- **回归矩阵**：`doc/test-matrix.md` 记录已验证/未验证项，改功能后请更新。

---

## 10. 版本历史（本分支）

| 版本 | 主题 |
| --- | --- |
| 1.4.0 / 1.4.1 | 审计后重做：Fluent 2 界面、55+ 测试、真机 E2E、反代 WS Origin 修复 |
| 1.4.2 | 虚拟键盘点击无反应、剪贴板双弹窗、远端 scrcpy 残留 |
| 1.4.3 / 1.4.4 | Root 特权采集（FLAG_SECURE）、触摸坐标修复、模式记忆、全面中文化 |
| 1.4.5 / 1.4.6 | 远程无画面（WS 媒体回退）、接入 fnOS 统一网关 |
| 1.4.7 | FN Connect 真根因：网关改写 Host 导致 WS 403 |
| 1.4.8 | 配置预设改展开可选、最大尺寸宽×高、竖屏布局、远程虚拟键盘 |
| 1.4.9 | 悬浮菜单形变、播放器式全屏、三档传输模式、WS 音频、Root 默认 auto |
| 1.4.10 | 球/菜单严格互斥、GPU 动画、可拖动贴边、全屏抽屉/键盘修复 |
| 1.4.11 | 全屏空白菜单框、菜单高度、全屏标题被顶出屏幕 |
| 1.4.12 | 触摸点球后补发 click 秒关菜单（手机全屏退不出） |
| 1.4.13 | 传输方式移入「高级」抽屉，投屏中随时可改 |
| 1.4.14 | **服务端反复崩溃/卡死**：WS 并发写 panic + agent 重复创建 |
| 1.4.15 | 设备中心/投屏页布局精简与视觉优化；深链配置恢复、首帧等待；WebRTC↔WS 回退 agent 串行化与泄漏修复 |

---

## 11. 交接清单

- [x] 源码与文档在本仓库（`main` 分支）
- [x] FPK / APK 构建可复现（脚本 + 版本 4 处 + sha 校验）
- [x] NAS 线上实例运行 1.4.14，备份到 `webscreen-1.4.13.bak`
- [x] 并发崩溃回归测试
- [ ] 发布 GitHub Release 并附 FPK/APK 产物（`dist/` 不入库，需在 Release 上传）
- [ ] 若继续远程优化：验证 FN Connect 下 WebRTC 是否可直通（选「同链路」实测），
      如可通则可把默认策略再向 WebRTC 倾斜
- [ ] 可选：WS 音频时钟对齐（当前固定缓冲，非严格同步）
- [ ] 可选：Root 模式下 UHID 的替代方案（如通过 `su 0` 单独起 UHID 进程）

---

## 12. 安全与凭据

- 仓库**不保存** GitHub 令牌；发布令牌放在 NAS 本机 `/root/.gh_token`（mode 600），
  推送脚本用 `GIT_ASKPASS` 临时注入，不写入 `.git/config`、不出现在命令行。
- 应用认证：首次运行生成随机 PIN，可在「设置 → 安全」修改；`-no-auth` 仅调试用。
- 日志/截图中可能含设备序列号与画面，对外分享前脱敏。
- 设备控制权默认「多人可控制」，可切「单控制者」/「只读」。
