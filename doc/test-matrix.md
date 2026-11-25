# WebScreen 回归测试矩阵（18 项）

> 版本：WebScreen 1.4.0 · 测试日期：2026-11-03
> 测试环境：Linux amd64 · Go 1.27.3 · 真机 Samsung SM-F731U（Android 16，adb serial `R5CW7163HAM`）
> 依据：`doc/api.md` 接口契约、`doc/audit/*` 已确认的 P0/P1 风险、task-3 测试要求。
> 图例：
> - ✅ **已验证（自动化）**：`go test` 可重复执行，属于 CI 门禁。
> - ✅ **已验证（真机）**：本次在真机 SM-F731U 上实际跑通并记录了输出。
> - ⚠️ **部分验证**：只验证了其中一层（如 HTTP 层/驱动层），端到端未验证，已注明边界。
> - ❌ **未验证**：当前环境无法验证（无浏览器 / 需人工操作 / 需 NAS 或 Android 构建环境），**不写成已通过**。

---

## 1. 测试矩阵

| # | 回归项 | 类型 | 状态 | 验证方式 / 命令 | 证据与说明 |
|---|---|---|---|---|---|
| 1 | `/healthz` 200 判定：`RUNNING` / `DEGRADED` / `STARTING` / `RECOVERING` | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestHealthzEndpoint\|TestHealthViewStatusMapping' -v` | `webservice/health_test.go`、`webservice/api_test.go` |
| 2 | `/healthz` 503 判定：`STOPPED` / `STOPPING` / `ERROR`；且不泄漏设备名/IP/PIN/session | 自动化 | ✅ 已验证（自动化） | 同上 | 响应仅含 status/state/version/uptime/time/mode/home/data_dir |
| 3 | 统一状态机：迁移记录及 30 条环形上限、组件聚合 `RUNNING↔DEGRADED`、失败计数、错误去重与 100 条环形、恢复计数、audit 环形 | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestHealthRegistry' -v` | `webservice/health_test.go` |
| 4 | `/api/status` 契约：state/state_since/version/mode/auth_enabled/devices/sessions/pipeline/recovery/components/last_error/warnings | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestStatusEndpointContract\|TestStatusPipelineSummary' -v` | 字段存在性 + 类型 + 取值断言；pipeline 指标用注入的假会话验证 |
| 5 | `/api/diagnostics` 契约：status/build/runtime/config/devices/pipelines/sessions/errors/transitions/audit_log | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestDiagnosticsEndpointContract' -v` | `runtime.go_version`、`scrcpy_version`、`video_stall_threshold_ms=6000`、client stats 合并均有断言 |
| 6 | 认证中间件：无 token 401 `{"error":"unauthorized"}`；`Accept: text/html` 302 `/unlock`；Cookie / Bearer 均放行；伪造 token 拒绝；启用 PIN 后**下一条请求**立即生效 | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestAuthMiddleware' -v` | 公开路由 `/healthz`、`/api/auth/info`、`/api/unlock` 不受影响 |
| 7 | 解锁与爆破防护：错误 PIN `leftTries` 递减、5 次后锁定 + `lockUntil`、锁定期间正确 PIN 也拒绝、按 IP 隔离；认证关闭时 `/api/unlock` 为 no-op success | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestUnlockLockout\|TestUnlockWhenAuthDisabled' -v` | 锁定记录有 mutex 保护（审计 P0-01 回归） |
| 8 | PIN 管理：`/api/auth/pin` 6 位数字校验、修改、显式关闭 + warning、落盘、`jwt.key` 跨重启稳定、logout 清 Cookie | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestSetPINEndpoint\|TestAuthInfoAndLogout\|TestPINPersistence\|TestJWTPersistence' -v` | 设置页「关闭 PIN 的二次确认」属 UI，未验证（见 #18） |
| 9 | `/api/session/stats` 404/成功合并、`/api/session/keyframe` | 自动化 + 真机 | ✅ 已验证（自动化 + 真机） | `go test ./webservice -run 'TestSessionStatsEndpoint\|TestSessionKeyframeEndpoint' -v`；E2E 内真实 POST | E2E 中 `rtt=12.5` 成功写回 `/api/diagnostics`；keyframe 返回 `ok=true` |
| 10 | WebRTC 端到端视频：WS `/screen/ws` 收 `AgentConfig`（`device_port` 必须是字符串）→ answer → ICE → H264 RTP 收流 | 自动化（需真机） | ✅ 已验证（真机） | `WEBScreen_E2E_DEVICE=R5CW7163HAM go test ./test/ -run '^TestWebRTCE2E$' -v -timeout 300s` | 无浏览器 pion 客户端：`RTP video: packets=36 bytes≈41.9KB frames>0 codec=video/H264` |
| 11 | 音频通道：Opus RTP 收流 | 自动化（需真机） | ✅ 已验证（真机） | 同上 | `audio_packets=6~7 audio_codec=audio/opus` |
| 12 | pipeline/session 指标：`pipeline.agents>=1`、`video_codec` 非空、`agent.video_frames/video_bytes` 持续增长、`sessions.active>=1`、`connection_state/ice_state` 不再恒为 `new` | 自动化（需真机） | ✅ 已验证（真机） | 同上 | `pipeline={Agents:1 Alive:1 Degraded:0 VideoCodec:map[h264:1] AudioCodec:map[opus:1]}`；`video_frames 3→8`；`connection="connected" ice="connected"` |
| 13 | 控制权治理 `/api/control/{state,mode,take,release,heartbeat}`：multi/single/readonly、无会话 404、不存在 receipt 409、readonly 下 take 409、force 抢占、owner-only release/heartbeat、`audit_log` 记录 | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestControl' -v` | 服务端强制，不依赖 UI；浏览器实际操作未验证 |
| 14 | 日志轮转 `utils/logfile.go`：超限后**原地裁剪**、`os.SameFile` inode 不变、裁剪后同 fd 继续追加可见、半行丢弃、重开已存在大文件会计入已有大小、Close 后写入报错 | 自动化 | ✅ 已验证（自动化） | `go test ./utils -run 'TestRotatingFileWriter' -v` | 覆盖修复前「O_WRONLY 导致 rotate 永远失败、日志无限增长」的真实 bug |
| 15 | scrcpy 回归：`newSCID()` 必须 ≤ `0x7fffffff`（否则 Java `Integer.parseInt(...,16)` 抛 `NumberFormatException`；本次真机实测踩到过）；帧头 12 字节解析 flags/PTS/Size | 自动化 | ✅ 已验证（自动化） | `go test ./sdriver/scrcpy -run 'TestNewSCIDFitsJavaPositiveInt\|TestReadScrcpyFrameHeader' -v` | 20000 次生成断言 8 位小写 hex 且 ≤ `0x7fffffff`，并断言保持随机性 |
| 16 | WebSocket Origin 校验：同源允许、跨源拒绝（防 CSWSH）、无 Origin（非浏览器客户端）允许、`webscreen_allow_any_origin=1` 还原宽松行为；`webscreen_trusted_proxies` 默认不信任 | 自动化 | ✅ 已验证（自动化） | `go test ./webservice -run 'TestAllowedOrigin\|TestTrustedProxiesParsing' -v` | 审计 P0-02 回归 |
| 17 | 设备操作 API（key/rotate/volume/screenshot/screen-state/info）与文件管理（list/upload/download/rename/delete/install-apk）：参数校验、路径规范化/越界与符号链接逃逸拒绝、按设备归属校验 | 自动化 + 真机 | ✅ 已验证（自动化 + 部分真机） | `go test ./webservice -run 'TestDeviceOps\|TestFileManager' -v` | 测试覆盖 HTTP/校验层；真机另验证：`/info` 200（18 编码器/电量/1080x2640）、`/screenshot` **200 image/png 1080x2640**、`/files/list` 200、`/data/local/tmp` 上传→下载 SHA256 一致→重命名→删除闭环、路径穿越 403。**按键/旋转/亮灭屏实际生效、真实 APK 安装未执行**（见 #18） |
| 18 | 人工 / 环境相关回归清单 | 需真机 / 需人工 | 混合（逐项列出） | 见下方子项 | 只把实际验证过的写成已验证 |

### #18 子项明细（不伪造）

| 子项 | 状态 | 证据 / 说明 |
|---|---|---|
| 虚拟显示 `new_display`（`new_display=1280x720/320`）真机出画面 | ✅ 已验证（真机） | `doc/virtual-display-feasibility.md` §4：服务端日志 `New display: 1280x720/320 (id=5378)`，`video_frames=36 bytes=163182 first_frame=537ms size=1280x720` |
| 指定应用启动 `start_app` | ✅ 已验证（真机） | 同上：`Starting app "设置" [com.android.settings] on display 5378` |
| 控制通道 `ACK_CLIPBOARD` 解析 / 不失步 | ✅ 已验证（真机，sdriver 层） | 同上：连续两次 `SET_CLIPBOARD` 后 `GET_CLIPBOARD` 读回文本；**WebRTC DataChannel→设备实际注入**未端到端验证 |
| 截图在真机实际生效 | ✅ 已验证（真机） | `POST /api/device/ops/screenshot` → HTTP 200 `image/png`，`file` 识别为 `PNG image data, 1080 x 2640`，约 178 KB（Samsung SM-F731U） |
| 按键 / 旋转 / 亮灭屏在真机实际生效 | ❌ 未验证 | 只验证了参数校验路径；为避免在真机产生用户可见副作用，未执行 up/down/rotate/power 等实际动作，需人工确认 |
| Android APK 构建 | ✅ 已验证（构建） | `./gradlew assembleDebug` 成功；`aapt2 badging`：`versionName=1.4.0 minSdk=26 targetSdk=34`；`foregroundServiceType=0x40000012`（connectedDevice\|mediaPlayback\|specialUse）；含 `lib/arm64-v8a/libwebscreen.so`（aarch64 ELF） |
| Android APK：Android 15/16 前台服务实际行为、开机自启、熄屏保活、状态机时序 | ❌ 未验证 | 需 Android 真机安装 APK 后人工验证（未在本环境安装，交付说明中已标注） |
| fnOS FPK 构建 | ✅ 已验证（构建） | `bash scripts/build-fpk.sh` 成功：版本 1.4.0、17.5 MB；双层 tar 校验（外层 manifest/cmd/config/ICON/app.tgz，内层 `bin/webscreen` + `ui/config`）通过 |
| fnOS FPK：安装/升级/重启链路（升级后新版生效、无残留旧进程、健康检查判定） | ❌ 未验证 | 需 NAS（fnOS）环境安装 `.fpk` 后人工验证 |
| Docker 配置与 PIN 参数处理 | ✅ 已验证（配置层） | `docker compose config` 解析通过；entrypoint PIN 逻辑模拟：`PIN=DISABLED`/空 → `-no-auth`，`PIN=123456` → `-pin 123456`（修复了原来把 DISABLED 传给 `-pin` 导致启动即崩的 P0） |
| Docker 镜像实际构建/启动 | ❌ 未验证 | 完整镜像含 Ubuntu+Xorg+Sway，体积大；未在本环境构建运行 |
| 前端 `/console`、`/screen/:id`、`/unlock`：页面加载、无 CDN 依赖、运行时错误 | ✅ 已验证（无头 Chromium + 真机数据） | Playwright + Chromium 加载三个页面：**pageerror 0 / console error 0**，`externalRequests: []`（确认无 CDN）；工作台真实链路出画面（`Connected · 1080x2640 · FPS · RTT`）；解锁页错误 PIN `leftTries=4`、正确 PIN 跳转 `/console`；About 显示 `AGPL-3.0` |
| 虚拟键盘：单击打开面板、按键注入到设备 | ✅ 已验证（无头 Chromium + 真机） | 修复「按钮被两处绑定导致 toggle 双触发」后：单击即 `#virtual-keyboard.vk-visible`（72 键）；按 `a`+`Enter` 后 `/api/diagnostics` 的 `agent.control_events` 0→5；设备侧 `dumpsys input` 出现 `webscreen Virtual Keyboard`（UHID 设备真实创建） |
| 会话结束清理：远端 scrcpy server 与 UHID 设备 | ✅ 已验证（真机） | 浏览器关闭后：`ps -A \| grep com.genymobile.scrcpy` = 0、`dumpsys input \| grep 'webscreen Virtual Keyboard'` = 0；服务端日志 `killed remote scrcpy server [pid...] for scid=...` |
| Root 特权采集：Android 16 真机（KernelSU，ADB 已授权） | ✅ 已验证（真机） | 标准模式同一 PIN 界面：解码后 `dark_ratio=0.9999`（黑）；`capture_mode=root`：`mean_luma=24.94 / dark_ratio=0.0021`（可见）；界面切换模式自动重建 Agent 且保持 Connected。能力 API：`system_uid_available=true`。详见 `doc/root-capture-feasibility.md` §6 |
| Root 特权采集：权限边界 | ✅ 已验证（真机） | `su 0`(uid 0) + secure 显示 → `SecurityException: Requires CAPTURE_SECURE_VIDEO_OUTPUT`；`su 1000`(AID_SYSTEM) 才成功 —— 证明 root 不足、必须 system uid |
| Root 特权采集：失败回退标准模式 | ⚠️ 部分验证 | 代码路径：能力探测失败/启动失败 → Agent 自动改回 `standard` 并通过数据通道提示；未在无 root 真机上实测 |
| Root 特权采集：触摸坐标映射（1.4.4 修复） | ✅ 已验证（真机） | 服务端日志：客户端视频坐标 (220,972)/(220,540)/(220,108) → 注入设备坐标 (540,2376)/(540,1320)/(540,264)，分别落在 90%/50%/10% 位置（修复前为原样注入，点底部只到 37%） |
| Root 特权采集：模式记忆 | ✅ 已验证（浏览器端真机回归） | 工作台切换 root → 写入该设备配置 → 刷新后新会话自动以 root 启动（服务端日志连续两次 `PRIVILEGED scrcpy server`） |
| Root 特权采集：Android 12/13/14/15 与其它 ROM | ❌ 未验证 | 仅 Android 16（Samsung SM-F731U）验证；不同版本 `VirtualDisplayConfig` 差异未测，不宣称支持 |
| Root 特权采集：SELinux Enforcing | ❌ 未验证 | 测试机为 Permissive（本机现状，未修改）；Enforcing 下 su 域行为需另测 |
| Root 特权采集：UHID | ⚠️ 已知限制 | 特权模式 server 以 uid 1000 运行，不在 `uhid` 组 → `can_uhid=false`（触摸/键盘/剪贴板走控制通道仍可用） |
| 远程访问：WebSocket 传输（1.4.5） | ✅ 已验证（真机 + 真实 Chrome） | 强制 `transport=websocket`：画面 588×1440、`mean_luma` 与 WebRTC 一致（230.87 vs 230.89）；触摸事件经 WS 到达服务端并注入（日志 4 条 type=0x02） |
| 远程访问：WebRTC 失败自动回退 | ✅ 已验证（模拟） | 测试中让 `RTCPeerConnection` 构造抛错（等价于隧道内无法 WebRTC），会话自动切换 WebSocket 并出画面；服务端日志出现 `[ws-media] serving device ...` |
| 统一网关：前缀路由（1.4.6） | ✅ 已验证（本地模拟网关） | Unix socket 0666；`/app/webscreen/healthz`、`/console`、`/screen/...`、`/static/*`、`/api/*` 全部 200；裸前缀 307；HTML 注入 `<base href="/app/webscreen/">`；直连根路径回归 200 |
| 统一网关：浏览器端到端 | ✅ 已验证（真实 Chrome + WebSocket 代理） | 经 `/app/webscreen/console` 加载 0 个 HTTP 错误，串流页正确解析设备配置，WebSocket 媒体出画面 588×1440（mean_luma 240.87） |
| 统一网关：SSO 信任 | ✅ 已验证（模拟 X-Trim-Userid） | 开 PIN 时网关注入用户头可免登录进入控制台；TCP 直连无法伪造（监听器会删除该头） |
| 远程访问：FN Connect 真实环境根因 | ✅ 已定位（NAS 日志取证） | 网关转发 Host=localhost，Origin=https://jiazhenhui.fnos.net → `/screen/ws` 全部 403（日志原文）。1.4.7 放行网关认证+HTTPS 同源请求 |
| 远程访问：网关 Origin 放行 | ✅ 已验证（HTTPS 网关模拟 + 真实 Chrome） | Host 改写为 localhost、注入 fnOS 用户头、HTTPS 页面：日志 `allowing WebSocket through fnOS gateway`，会话建立、ws-media 推送 |
| 远程访问：FN Connect 真实浏览器复测 | ⏳ 待用户刷新页面确认 | 已热修复到 NAS 上的应用（1.4.7），刷新即可验证 | 本地以「WebRTC 不可用」模拟覆盖了同样的失败路径；真实隧道差异（WebSocket 路径、鉴权）需用户实测 |
| 设备卡片操作按钮（1.4.5） | ✅ 已验证（真实 Chrome） | 4 个按钮 35×35px（原 27px 的 1.3 倍），与「开始串流」同一行（卡片底栏高度 43px） |
| 参数预设（1.4.8） | ✅ 已验证（真实 Chrome） | 配置页/设置页/工作台抽屉均为「输入框 + ▾ 展开列表」；无遗留 chip 行；最大尺寸列表按设备 1080×2640 生成 864×2112 / 720×1760 / 540×1320 / 360×880，选择后写入长边值 2112 |
| 手机竖屏布局（1.4.8） | ✅ 已验证（390×844 模拟） | 顶栏 40px、底栏 47px；高级设置从整屏改为底部抽屉（高 658px，画面仍可见）；虚拟键盘缩放至 27px 键高并位于底栏上方 |
| 远程 WS 模式虚拟键盘（1.4.8） | ✅ 已验证（WS 传输 + 真实 Chrome） | 点击键盘弹出面板、提示「虚拟键盘 — UHID 键盘」，会话保持「已连接」，不再出现「连接已关闭」 |
| 悬浮菜单（1.4.9） | ✅ 已验证（真实 Chrome） | 圆形 48px ↔ 菜单框 216px 形变展开/收回；14 个控制按钮；竖屏一屏、横屏/矮屏内部滚动（scrollTop 可用）；滑动后点击计数 0、正常点击 1 |
| 全屏播放器式（1.4.9） | ✅ 已验证（真实 Chrome） | 进入全屏 FAB 透明度 0、无任何遮挡；点画面 FAB 出现；3.6s 后自动隐藏；退出全屏恢复 |
| 传输三档模式（1.4.9） | ✅ 已验证（真实 Chrome + 真机） | 同链路/分离在 WebRTC 与 WS 回退下均出画面；分离 WS 回退音频解码 506 帧、缓冲 0.35s；无音频模式无音轨且服务端 audio=false |
| WS 远程音频（1.4.9） | ✅ 已验证 | WS 回退时 Opus 经 WebCodecs 解码播放（441~506 帧/13s，AudioContext running） |
| 自动默认策略（1.4.9） | ✅ 已验证 | 局域网直连→WebRTC 有音轨；FN Connect HTTPS→WebRTC 优先/失败回退 WS（音频缓冲 0.35s）；无 capture_mode 配置且有 Root→`capture mode auto` 用 su 1000 特权采集 |
| 球/菜单互斥 + 可拖动（1.4.10） | ✅ 已验证（真实 Chrome） | 展开后球 `visibility:hidden`、菜单在球原位置展开；收起中球仍隐藏、菜单缩小；结束后球恢复；拖动球松手吸附最近左右边缘，位置写入 settings（fabSide/fabTopPct），菜单跟随球所在侧 |
| 悬浮菜单动画（1.4.10） | ✅ 已验证 | transitionProperty 仅 `transform, opacity, border-radius`（无 width/height 重排）；展开/收起使用合成动画 |
| 全屏高级抽屉/键盘（1.4.10） | ✅ 已验证（真实 Chrome + 真机） | 全屏下点「高级」抽屉可见（z-index 320、位于 `#wb` 内）；虚拟键盘在全屏可见（z-index 340、位于 `#wb` 内）；Root 采集（CanUHID=false）时键盘按钮不隐藏，自动按键注入，实测单键产生 down+up 两个事件 |
| 全屏菜单空白框/高度（1.4.11） | ✅ 已验证（真实 Chrome + 真机） | 全屏关闭状态菜单 opacity=0（不再出现空白圆角框）；展开后标题完整、14 按钮 + 缩放 + 统计全部可见（body client=scroll=332）；菜单 max-height=`calc(100dvh - 16px)`，全屏下不再被 translateY 顶出屏幕 |
| 触摸点开悬浮菜单（1.4.12） | ✅ 已验证（真实 Chrome 触摸模拟） | 触摸轻点球：菜单保持展开（之前被补发 click 命中菜单按钮而秒关）；菜单内点「全屏」可进入；全屏下触摸点球可打开菜单；再点「全屏」可退出；鼠标点击不受影响 |
| 高级设置内传输方式（1.4.13） | ✅ 已验证（真实 Chrome） | 高级抽屉顶部出现「传输方式」下拉，短标签完整显示（scrollWidth=clientWidth=148），选择后写入 localStorage and toast「已保存，重新连接投屏后生效」；采集模式默认显示「自动」 |
| WS 并发写崩溃（1.4.14） | ✅ 单元回归测试 | 视频×2 生产者 + 音频生产者 + 3 订阅者并发广播，200/400 帧无 panic（此前必 panic）；每个订阅者单一写协程；队列满不阻塞、丢旧帧并请求关键帧 |
| agent 重复创建（1.4.14） | ✅ 已修复 + 日志验证 | 驱动启动期间（Alive=false）第二个订阅者不再重建 agent；消除双 scrcpy server 与每 8 秒 `Video capture reset` 循环 |
| 前端：触屏/物理键盘的实际手感、坐标映射真人操作、虚拟键盘组合键语义 | ❌ 未验证 | 需人工在真机浏览器逐项操作确认 |
| 前端：文件上传/重命名/删除/APK 安装的实际写操作 | ⚠️ 部分验证 | 只读验证了真实 `/sdcard` 列表；写操作有二次确认与后端错误透出，未实际执行 |
| 设置页关闭 PIN 的二次确认交互 | ❌ 未验证 | 属前端交互（后端接口已由 #8 覆盖） |

---

## 2. 如何运行

无设备（CI / 日常）：

```bash
export PATH=/usr/local/go/bin:$PATH
./scripts/test-all.sh
# 或分别执行：
go vet ./...
go test ./... -count=1
```

有真机（本环境）：

```bash
export PATH=/usr/local/go/bin:/opt/android-sdk/platform-tools:$PATH
WEBScreen_E2E_DEVICE=R5CW7163HAM ./scripts/test-all.sh
```

- `scripts/test-all.sh` 顺序执行 `go vet`、`go test ./...`（跳过 E2E 以免重复跑），再单独跑 E2E，最后打印 `PASS/FAIL/SKIP` 汇总；任一步失败则退出码非 0。
- 未设置 `WEBScreen_E2E_DEVICE` 时 E2E 输出 `--- SKIP: TestWebRTCE2E` 并说明原因，**不会伪造通过**。
- 需要 race 检测时加 `WEBScreen_TEST_RACE=1 ./scripts/test-all.sh`（CI 默认执行 `-race`）。

---

## 3. 最近一次运行结果（2026-11-03 本机）

```
$ go vet ./...
（无输出，退出码 0）

$ go test ./... -count=1
ok   webscreen
ok   webscreen/sdriver/scrcpy
ok   webscreen/streamAgent
ok   webscreen/test
ok   webscreen/utils
ok   webscreen/webservice

$ WEBScreen_E2E_DEVICE=R5CW7163HAM go test ./test/ -run '^TestWebRTCE2E$' -v -count=1
=== RUN   TestWebRTCE2E
    E2E device: R5CW7163HAM (SM-F731U)
    webrtc_init: device_identifier=android_R5CW7163HAM_127.0.0.1_0 receipt=0 answer_sdp=5436 bytes
    webrtc_metainfo: capabilities=map[can_audio:true can_clipboard:true can_control:true can_uhid:true can_video:true ...]
    RTP video: packets=37 bytes=41919 frames=1 codec=video/H264 audio_packets=6 audio_codec=audio/opus
    /api/status: state=RUNNING pipeline={Agents:1 Alive:1 Degraded:0 VideoCodec:map[h264:1] AudioCodec:map[opus:1]} sessions={Active:1 Devices:1 MaxPerDev:4}
    /api/diagnostics: agent.video_frames=9 (first=4) agent.video_bytes=158329 (first=90622)
    /api/session/stats merged into diagnostics: rtt=12.5 connection="connected" ice="connected"
--- PASS: TestWebRTCE2E (16.66s)
```

## 4. CI

新增 `.github/workflows/test.yml`（未改动 `build.yml` / `build-fpk.yml` / `go.yml` 的构建逻辑）：

- `go vet ./...`
- `go test ./... -count=1 -race -timeout 300s`
- 单独跑 E2E 客户端；CI 无设备时打印 `SKIP`，退出码 0。

> 本次只在本机验证了等价命令；GitHub Actions 尚未实际触发（本环境无法 push/触发 workflow），
> 因此 CI 状态标记为「本地等价验证通过，Actions 未运行」，不写成「CI 已绿」。
