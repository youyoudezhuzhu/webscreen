# Webscreen

在浏览器里查看并操控 Android 手机画面 —— 自托管、基于 WebRTC，Android 侧基于 [scrcpy](https://github.com/Genymobile/scrcpy)。

> 本仓库是 [huonwe/webscreen](https://github.com/huonwe/webscreen) 的增强分支：**保留上游全部功能**，并新增了下面这些能力。

![设备中心](doc/assets/ui-console-1.4.0.png)

<sub>设备中心（1.4.0 新版界面）：左侧导航 + 紧凑设备卡 + 状态统计 + 无认证风险提示。截图中的设备序列号已打码。</sub>

| 连接诊断 | 系统设置 |
| --- | --- |
| ![诊断](doc/assets/ui-diagnostics-1.4.0.png) | ![设置](doc/assets/ui-settings-1.4.0.png) |

---

## 🚀 1.4.0 / 1.4.1：从「能用的投屏工具」到「可靠的远程控制平台」

> **1.4.15 发布**：设备中心与投屏页布局精简、视觉优化；深链 / 书签直接打开投屏页时自动从服务端
> 恢复参数；首帧到达前显示「已连接，等待画面…」而非黑框。同时修复 WebRTC→WebSocket 回退时
> **两套传输并发启动 scrcpy**，导致 reverse 隧道互删、`Connection refused` / accept 超时的老问题：
> 现在按设备共享同一把初始化锁，启动、清理与重建严格串行，慢启动期间会话关闭会回收新 agent；
> scrcpy accept 预算由 5 秒放宽到 15 秒，模拟器/慢设备不再未启动完就判超时。
>
> **1.4.14 修复（严重）**：修复服务端反复崩溃/卡死。根因有两个并发缺陷：
> ① 视频、音频、控制反馈三个 goroutine 同时写同一个 WebSocket 连接，触发
> gorilla/websocket `panic: concurrent write to websocket connection`，整个进程崩溃重启；
> ② `ensureAgent` 在驱动启动完成前（`Alive()` 仍为 false）就把正在启动的 agent 关闭重建，
> 导致同时存在两个 scrcpy server、`Video capture reset` 每 8 秒循环、进程泄漏。
> 现改为每个订阅者一个发送队列 + 单一写协程（队列满丢旧帧并请求关键帧），
> agent 重建增加 12 秒启动宽限期；新增并发回归测试。
>
> **1.4.13**：传输方式（自动/同链路/分离/无音频）移入投屏页 **高级设置** 抽屉顶部，投屏中随时可改
> （保存后重新连接生效）；下拉标签精简为「自动（推荐）/同链路（略延迟）/分离（画面优先）/无音频（最低延迟）」，
> 不再被截断；采集模式弹窗默认值修正为「自动」（与驱动默认 Root 优先一致）。
>
> **1.4.12 修复（重要）**：手机触摸点开悬浮菜单后，浏览器补发的 click 会命中刚展开在手指位置的菜单按钮，
> 导致菜单「一开就关 / 全屏里退不出去」；现在触摸点开会抑制这一次补发 click，菜单稳定保持展开。
>
> **1.4.11 修复**：全屏下不再出现关闭状态的空白菜单框（仅展开的菜单可见）；菜单高度上限改为接近整屏
> （`calc(100dvh - 16px)`），14 个控制按钮 + 缩放 + 统计全部完整显示；同时修正全屏下菜单被额外
> `translateY(-50%)` 顶出屏幕、标题被截断的问题。
>
> **1.4.10 修复**：悬浮菜单改为**严格的「球 ⇄ 菜单」二选一**（展开时球立即隐藏、收起后球才出现，不再同时存在）；
> 动画只动 `transform/opacity`（GPU 合成，不再重排宽高，明显更顺）；**悬浮球可拖动、松手自动贴边并记住位置**；
> 全屏下「高级」抽屉与虚拟键盘恢复可见（移入全屏元素内部并提高层级）；Root 采集禁用 UHID 时
> **虚拟键盘自动改用按键注入**（组合键受限）。
>
> **1.4.9 发布**：投屏界面改为**右侧圆形悬浮菜单**（点击形变成菜单框、再点 ✕ 收回成圆，菜单可上下滑动且滑动不会误触按钮）；
> **全屏改为视频播放器式**（默认零遮挡，点画面才出现悬浮按钮，3.2 秒自动隐藏）；传输方式新增三档
> **自动 / 同链路 / 分离 / 无音频**（默认自动：局域网音画低延迟、FN Connect 画面低延迟+音频约 350ms 延迟）；
> WebSocket 远程模式**新增 Opus 音频**；有 Root 的设备**默认自动使用 Root 特权采集**。
>
> **1.4.8 体验修复**：配置项预设改为**点击 ▾ 展开可选、也可直接输入**（不再是输入框上方一排按钮）；
> 「最大尺寸」按目标设备真实分辨率显示为**宽×高**预设（如 864×2112），仍可手填；手机**竖屏**优化：
> 顶栏/底栏更紧凑、高级设置改为**底部抽屉**（保留画面可见）、虚拟键盘缩放适配；修复远程
> （WebSocket 传输）模式下点虚拟键盘提示「连接已关闭」的问题。
>
> **1.4.7 修复（FN Connect 实测根因）**：经 fnOS 网关转发时 **Host 被改写为 `localhost`**、
> 浏览器 Origin 是 FN Connect 域名，原 Origin 校验把 `/screen/ws` 全部 403 → 无信令/无画面。
> 现在网关已认证请求（`X-WS-Gateway` + `X-Trim-Userid`）且为 HTTPS 同源时放行；网关访问自动
> 优先 WebSocket 传输，不再先等 WebRTC 失败。
>
> **1.4.6 修复（FN Connect 关键）**：接入 **fnOS 统一网关**——应用注册 `gatewayPrefix=/app/webscreen`
> + `gatewaySocket=webscreen.sock`，后端监听 Unix socket 并处理前缀，前端全部改为 base 路径感知。
> 这样「WebScreen 控制台」桌面入口在 **FN Connect 远程访问**下走 fnOS 网关（HTTP+WebSocket），
> 配合 WebSocket 媒体传输即可远程出画面；局域网直连 `http://NAS:8079` 保持不变。
> 注意：升级到 1.4.6 后需从应用中心重启/重新打开入口，网关入口才会注册。
>
> **1.4.5 修复**：修复**飞牛 FN Connect 等远程访问下界面正常但画面不加载**——这类隧道只转发
> HTTP(S)/WSS，WebRTC 媒体无法穿透。现在会自动检测 WebRTC 失败并**切换到 WebSocket 传输**
> （WebCodecs 解码，画面正常，暂不支持音频），也可在「设置 → 传输方式」手动选择；
> 设备卡片操作按钮恢复原位置并放大到 1.3 倍。
>
> **1.4.4 修复与体验**：修复 Root 特权模式**触摸坐标偏移**（点底部实际按在屏幕中下位置）；
> 采集模式按设备**记忆保留**；移除工作台右上角重复的全屏/高级设置按钮；设备卡片操作按钮放大一倍；
> 配置弹窗与设置页**全面中文化**并增加码率/尺寸/帧率/DPI/分辨率等**预设**（仍可手动输入）；移除日文。
>
> **1.4.3 新增（实验性）**：Root 特权采集 —— 在已 root 且 ADB 获得 Root 的设备上，可按设备开启
> 「Root 特权」采集模式，显示标准 scrcpy 无法采集的 `FLAG_SECURE` 页面；默认关闭、失败自动回退。
> 原理/证据/限制见 [`doc/root-capture-feasibility.md`](doc/root-capture-feasibility.md)。
>
> **1.4.2 修复（重要）**：
> 1. **虚拟键盘点击无反应 / 剪贴板弹两个窗** —— 根因是同一个按钮被 `screen.js` 与对应
>    capability 模块**各绑定了一次 click**；虚拟键盘是 toggle，双触发等于「打开后立刻关闭」。
>    已移除重复绑定，新增 `scripts/check-frontend-bindings.sh` 静态守卫（故意注入错误验证过
>    它会变红），并纳入 `scripts/test-all.sh`。
> 2. **会话结束后远端 scrcpy server 残留** —— 浏览器关闭后，远端 `app_process` 有时不退出，
>    持续占用编码器（耗电/发热）并留下幽灵输入设备 `webscreen Virtual Keyboard`。现在
>    `driver.Stop()` 会按本会话唯一的 `scid` 精确杀掉该远端进程（不会误伤其它 scrcpy 会话）。
>
> **1.4.1 修复（重要）**：1.4.0 为防跨站 WebSocket 劫持引入的 Origin 严格校验，会误伤
> 通过**飞牛远程访问 / cloudflared / nginx 等反代**访问的场景（Host 被改写 → `/screen/ws` 403 →
> 画面一直「正在重连」）。1.4.1 已区分「同机反代」与「真正的跨站攻击」，并补充了拒绝原因日志与
> `webscreen_allowed_origins` / `webscreen_strict_origin` 配置项。详见
> [`doc/fnos-fpk.md`](doc/fnos-fpk.md#311-远程访问与反向代理141-修复)。
> 临时规避：直接访问 `http://<NAS-IP>:8079` 可正常投屏。

这一版是一次系统性升级（审计 → 修复 → 重设计），重点不是加功能，而是**让它长期运行也靠得住、坏了能自己恢复、界面像现代桌面工作台**。

### 稳定性

- **统一服务状态机**：`STOPPED / STARTING / RUNNING / DEGRADED / RECOVERING / STOPPING / ERROR`，
  由服务端唯一维护，Web UI 与 Android App 只订阅展示；**不再用 PID 是否存在判断服务好坏**。
- **健康检查与诊断**：`/healthz`（200/503，含版本与运行时长）、`/api/status`（设备/会话/组件状态）、
  `/api/diagnostics`（RTT、丢包、FPS、码率、编码器、Agent 帧计数、错误环、状态迁移、访问审计）。
- **自动恢复**：视频长时间无帧 → 先请求关键帧 → 仍无帧则重建 scrcpy Agent；指数退避 2s→60s，
  连续 5 次失败熔断冷却 2 分钟，**不会无限重试烧 CPU 或刷屏**。
- **断线重连**：浏览器刷新/断网/切 Wi-Fi 后立即释放旧会话（PeerConnection、Track、Agent 名额），
  重连自动恢复；最后一个观众离开后 scrcpy 会停止，不再空转。
- **资源回收**：修复每次重建泄漏的 goroutine、失败路径泄漏的 PeerConnection、控制回调绑定旧 Agent、
  多设备共用固定 scid/端口导致第二台设备无法串流、进程组未回收导致重连失败等问题。
- **协议修正**：控制通道 `ACK_CLIPBOARD`/`UHID_OUTPUT` 报文解析（原实现会读错长度使控制通道假死）、
  音频中断不再杀掉整条视频流、跳过 OpusHead 配置帧、控制消息越界 panic 修复。

### 安全

- **默认不再裸奔**：直接运行二进制时首次启动会**生成并持久化随机 PIN**；确实要无认证必须显式 `-no-auth`。
- JWT 密钥持久化（重启不再强制重新登录）、PIN 恒定时间比较、失败锁定、跨站 WebSocket 拒绝、
  不信任任意 `X-Forwarded-For`。
- **控制权治理**：多人可控制 / 单控制者（租约 + 心跳 + 交接）/ 只读 三种模式，**服务端强制**。
- 访问审计日志：登录、PIN 变更、控制权取得/释放。

### 功能

- 设备操作 API：返回/主页/多任务/电源/锁屏/音量/静音/旋转/截图/屏幕开关/设备信息。
- 文件管理 API：浏览/上传/下载/重命名/删除/安装 APK（路径白名单 + 越界与符号链接校验）。
- 虚拟显示器与指定应用启动：完成可行性验证并修正参数语义
  （见 [`doc/virtual-display-feasibility.md`](doc/virtual-display-feasibility.md)）。

### 部署

- **fnOS FPK**：升级会「先停旧、再拉起、再用健康检查确认」；日志有上限并原地轮转；
  端口兜底清理不再依赖永远匹配不到的 `pkill -f`；显式导出 `DATA_LIBRARY_PATH`/`HOME`。
- **Docker**：修复 `PIN=DISABLED` 被当作 `-pin` 传入导致启动即崩的问题；运行数据持久化到卷。
- **Android APK**：服务状态改为真实生命周期（进程退出码 + `/healthz`），不再每 2 秒扫 `/proc`；
  前台服务与开机自启按 Android 15/16 要求修复；界面改为 Material 3 风格。

### 可验证性

- 新增 Go 单元测试、日志轮转断言、**无浏览器真机 E2E 客户端**（Pion 直接跑通 WebRTC 收流），
  以及覆盖 18 项场景的回归矩阵：[`doc/test-matrix.md`](doc/test-matrix.md)。
- 五份源码审计报告（约 4100 行，含文件:行号证据）：[`doc/audit/`](doc/audit/)。
- 接口契约（Web UI / APK / 运维脚本共用）：[`doc/api.md`](doc/api.md)。

---

## ✨ 本分支新增的功能

### 1. 飞牛 OS（fnOS）原生应用 —— 让 NAS 变成投屏服务器

上游需要自己编译并在命令行里运行；本分支提供现成的 **`.fpk`**：装到飞牛 NAS 后，**NAS 本身就是 WebScreen 服务端**，通过 **USB 有线 ADB** 或 **Wi-Fi ADB** 管理多台 Android 设备。

- 手机端**完全不用安装任何软件**，只需打开 USB 调试（或无线调试）并授权
- 设备列表区分 USB / 无线、显示授权状态、支持自定义命名、USB 热插拔、多设备并存
- 桌面入口「WebScreen 控制台」，浏览器访问 `http://<NAS 的 IP>:8079`
- 详细说明：[`doc/fnos-fpk.md`](doc/fnos-fpk.md)

### 2. Android 版 —— 手机自己就是服务端（无需电脑 / adb / Termux）

已 root 的手机装上 **`.apk`** 即可自投屏：服务跑在手机内部，不依赖 NAS、不依赖电脑、不依赖任何命令行工具。

- 要求：arm64、Android 8+、已 root
- 详细说明：[`doc/android-apk.md`](doc/android-apk.md)

### 3. Root 特权采集（实验性，1.4.3）

在已通过 KernelSU / Magisk / APatch 向 ADB 授予 Root 的设备上，可选 **Root 特权采集模式**，
采集标准 scrcpy 无法显示的 `FLAG_SECURE` 页面（例如锁屏/PIN、带安全标志的应用界面）。

- 默认关闭；按设备启用（标准 / Root 特权 / 自动 三档）
- 以系统 uid 1000 运行采集进程并创建安全镜像虚拟显示（**root uid 0 不够**，这是 Android 的设计）
- 不安装任何手机端组件、不修改系统分区/SELinux、不要求重启；会话结束自动清理
- 失败自动回退标准模式并提示原因；其它设备不受影响
- 仅解决 `FLAG_SECURE` 的合成屏蔽，**不针对 DRM/受保护内容**

原理、AOSP 证据、补丁与实测记录：[`doc/root-capture-feasibility.md`](doc/root-capture-feasibility.md)。

### 4. 受控端黑屏（隐私保护）

侧边栏一键让被控手机**屏幕熄灭但不锁屏** —— 设备保持唤醒，串流与触控全部照常，适合「需要遮挡画面、但还要继续操作」的场景。

- 只关闭背光，**不按电源键**，因此**不会锁屏**
- 关闭前记住原亮度，恢复时写回；离开页面自动恢复，不会把设备留在黑屏
- 按钮带**可见状态反馈**：成功或失败原因直接显示在页面上

### 5. 侧边栏虚拟键盘

点侧边栏键盘图标弹出屏幕键盘，直接向受控设备注入按键（走已有的 UHID 通道）。

- 5 行全键盘；`Ctrl` / `Shift` / `Alt` 点击锁定（适配触屏，无需长按）
- 面板可通过顶部把手拖动，隐藏时自动释放所有按键，避免卡键
- **可用于在锁屏界面输入密码**

### 6. 稳定性与体验改进

- 修复 Android 15 / 16 上「点启动就闪退」（ROM 的前台服务校验 + 自杀式 `pkill`）
- 修复 `failed to ensure agent: EOF`（根因是 scrcpy 会话失败路径漏清理，会污染后续连接）
- App 界面状态自动校正，不再需要手动「停止 → 启动」
- 前端资源禁缓存，升级后无需强制刷新浏览器

---

## 该下载哪个文件

| 你的情况 | 下载这个 | 装在哪里 | 手机端需要做什么 |
|---|---|---|---|
| 有**飞牛 NAS（fnOS）**，想让 NAS 管理手机 | `webscreen_<版本>.fpk` | **只装 NAS** | **不用装任何软件**，只需打开 USB 调试或无线调试并授权 |
| 手机已 **root**，没有 NAS / 不想用 NAS | `WebScreen-<版本>.apk` | **只装手机** | 不用 NAS、不用 adb、不用 Termux、不用电脑 |

> **无需同时安装两个文件** —— 两种方案得到的是同一个东西：一个在浏览器里操作手机画面的页面。

### 方案 A：飞牛 NAS —— 安装 `.fpk`

NAS 装上后就是 WebScreen 服务端，通过 USB 有线 ADB 或 Wi-Fi ADB 连接手机；局域网内任意浏览器访问 `http://<NAS 的 IP>:8079` 进入控制台。
安装 / 升级 / 端口 / 已知限制：[`doc/fnos-fpk.md`](doc/fnos-fpk.md)

### 方案 B：已 root 的 Android 手机 —— 安装 `.apk`

```
已 root 手机 → 安装 APK → 授予 root → 点「启动」
             → 局域网浏览器访问 http://<手机 IP>:8079
```

完整说明（含功能限制）：[`doc/android-apk.md`](doc/android-apk.md)

---

## 文档索引

| 文档 | 内容 |
| --- | --- |
| [`doc/handover.md`](doc/handover.md) | **交接文档**：架构、构建、部署运维、配置、排障手册、已知限制、版本历史 |
| [`doc/api.md`](doc/api.md) | HTTP / WebSocket 接口契约（状态、诊断、认证、控制权、设备操作、文件管理） |
| [`doc/fnos-fpk.md`](doc/fnos-fpk.md) | 飞牛 NAS 部署、升级、认证、日志与排障 |
| [`doc/android-apk.md`](doc/android-apk.md) | Root 手机自托管模式 |
| [`doc/test-matrix.md`](doc/test-matrix.md) | 回归测试矩阵（自动化 / 需真机 / 已验证 / 未验证） |
| [`doc/virtual-display-feasibility.md`](doc/virtual-display-feasibility.md) | 虚拟显示、独立应用窗口、多窗口的可行性验证 |
| [`doc/audit/`](doc/audit/) | 五份源码审计报告（Go 后端 / scrcpy 驱动 / 前端 / APK+FPK+CI / 参考项目对比） |
| [`doc/dev/architecture.md`](doc/dev/architecture.md) | 架构与状态机说明 |

## 完整功能

Android（基于 [scrcpy](https://github.com/Genymobile/scrcpy)）：

- 视频 / 音频 / 控制
- UHID 虚拟设备：鼠标、键盘、手柄
- 剪贴板同步
- 多指触控（带压力感应）
- H.264 / H.265
- 多路连接
- 受控端黑屏（见上）

Linux（Xvfb / Xorg / Sway）：视频、控制、触控、H.264/H.265、GPU（Xorg/Sway）

## 其他平台（上游用法）

同一份代码也可运行在 Termux、Linux、Windows、macOS（amd64 / arm64），或使用 Docker：

```bash
wget https://raw.githubusercontent.com/youyoudezhuzhu/webscreen/refs/heads/main/docker-compose.yml
docker compose up -d
```

默认端口 `8079`，可用 `-port 8080` 指定。认证方式：

```bash
./webscreen                 # 首次启动自动生成随机 PIN，打印在日志里并持久化到 pin.txt
./webscreen -pin 555555     # 指定 6 位 PIN
./webscreen -no-auth        # 显式关闭认证（危险：局域网内任何人都能控制设备）
```

其他常用参数：`-logfile <路径>`（带原地轮转，单文件 5 MiB 上限）、`-host`、`-port`、
`-local-root`（在已 root 的 Android 设备本机运行）、`-version`。
客户端需要支持 WebRTC（H.264 High Profile 或 H.265 Main Profile）的浏览器。

## 常见问题

- **自定义 Android 设备上 MediaCodec 0x80001001 崩溃**（硬编码 H.264 High Profile 所致）：把 `video_codec_options` 设为 `profile=1`

## 许可证

AGPL-3.0 —— 见 [LICENSE](LICENSE)。
