# WebScreen 在飞牛 OS（fnOS）上的部署

把 **飞牛 NAS 当作 WebScreen 服务端**：NAS 通过 **USB 有线 ADB** 或 **Wi-Fi ADB** 连接多台
Android 设备，浏览器打开 NAS 上的 Web UI 即可投屏与操作（视频、音频、鼠标、键盘、触摸、
剪贴板）。不需要在电脑上运行 webscreen，也不需要 Termux、Docker 或手动敲 adb 命令。

```
Android ──USB──┐
               ├─► 飞牛 NAS（webscreen + adb） ──► 浏览器 / 飞牛面板
Android ──WiFi─┘
```

包结构、生命周期脚本与构建方式遵循飞牛原生 `.fpk` 规范（见 `fnpack/`）。

---

## 1. 安装

**方式一：应用中心界面（推荐）**

应用中心 → 手动安装 → 选择 `webscreen_<version>.fpk` → 向导里选择运行权限：

- **超级管理员 (Root)（推荐）**：USB 直连需要访问 `/dev/bus/usb`，必须 root
- 普通用户 (Package)：只支持 Wi-Fi ADB

**方式二：命令行**（需要向导参数，否则会被拒绝）

```bash
trim-cli app install-fpk --remote-path /vol1/1000/workspace/webscreen-1.1.0.fpk \
  --volume-id 1 \
  --custom-parameters '[{"key":"wizard_webscreen_run_user","value":"root"}]' --yes
```

## 2. 升级

实测（`trim-cli` + App Center 后端）：**`app install-fpk` 对已存在的 appname 一律拒绝**，
即使 fpk 内版本号更高：

```
Error: app-center request POST /app-center/v1/install/task failed: {"code":10236}   # 应用已存在
```

因此升级走以下任一方式：

1. **应用中心界面**里对已安装的 WebScreen 选择新版 fpk（界面会走更新流程）；
2. 先卸载（向导中选 **保留数据**），再安装新版。

设备自定义名称、无线地址等数据存放在 `$TRIM_PKGVAR`，**升级/重装不会丢失**。

升级链路（1.4.0 起）：

1. `upgrade_init`：**先停服务**（`cmd/main stop` + 按端口兜底 kill + 删 PID），否则旧进程占用端口，
   新进程 bind 失败 —— 表现为「升级了但功能没变」；
2. 替换 `app/`（二进制与前端），数据目录不动；
3. `upgrade_callback`：修正权限 → **重新拉起服务** → 轮询 `/healthz` 确认真的起来了，
   失败会写错误到 `$TRIM_TEMP_LOGFILE` 并以非 0 退出（不会静默假装成功）。

升级后请务必用 `/healthz` 的 `version` 字段确认运行的是新版本。

## 3. 运行、停止与端口

| 项目 | 说明 |
| --- | --- |
| 控制台 | 桌面入口「WebScreen 控制台」→ `http://<NAS>:8079/console`（已验证可经飞牛远程访问，无需额外反代） |
| 默认端口 | **8079**（可用应用设置项 `webscreen_port` 覆盖；改后 `config_callback` 会自动重启应用生效） |
| 启动 | 应用中心「启动」，或 `cmd/main start`：先确保 adb server 在跑，再以自身 bin 目录为工作目录启动 webscreen |
| 停止 | 应用中心「停止」，或 `cmd/main stop`：SIGTERM → 兜底 SIGKILL，清理 webscreen 与残留 `scrcpy.Server`；**仅当 adb server 是本应用启动的**（`$TRIM_PKGVAR/adb-started-by-app` 标记）才关闭它，避免影响 NAS 上其它使用 adb 的程序 |
| 状态 | `cmd/main status`：**以 `/healthz` 健康检查为准**——健康检查通过返回 0，否则返回 3 |
| 健康检查 | `http://127.0.0.1:8079/healthz`：返回 `state`/`version`/`uptime`，200=可用、503=不可用 |
| 诊断接口 | `/api/status`（状态/设备/会话/组件）、`/api/diagnostics`（RTT/丢包/FPS/编码器/Agent/错误/审计日志） |
| 运行版本 | `curl -s http://127.0.0.1:8079/healthz \| grep version` —— 升级后先看这里，确认新版本真的在跑 |

## 3.1 安全与认证（1.4.0 起）

- 首次安装后默认 **无认证模式**：控制台会显示醒目风险提示，任何人都能访问 `http://<NAS>:8079` 并控制设备。
- 启用方式：控制台「设置 → 安全」输入 6 位 PIN → 保存。PIN 会写入
  `$TRIM_PKGVAR/pin.txt`（权限 0600），**重启/升级后自动继续生效**，无需重新配置。
- 也可以在 fnOS 应用设置里配置环境变量 `webscreen_pin`（优先级高于 `pin.txt`）。
- JWT 会话密钥持久化在 `$TRIM_PKGVAR/jwt.key`：服务重启不会把所有人踢下线。
- 登录失败 5 次锁定该 IP 10 分钟；`/api/diagnostics` 的 `audit_log` 记录登录与 PIN 变更。
- 反向代理场景：默认**不信任** `X-Forwarded-For`（防伪造 IP 绕过锁定）；如确实经代理访问，
  在应用环境变量里设置 `webscreen_trusted_proxies=<CIDR>`（例如 `127.0.0.1/32`）。
- 跨站 WebSocket 默认拒绝（防「任意网页接管设备」）；如确有特殊反代需求可设
  `webscreen_allow_any_origin=1`，但不建议。

## 3.1.1 远程访问与反向代理（1.4.1 修复）

**症状**：通过飞牛「远程访问」域名（例如 `https://webscreen.xxx.fnos.net`）或其它反代访问时，
控制台能打开、设备列表正常，但点「投屏」后画面一直显示
`Connection lost — reconnecting / Signalling error`，服务端日志出现：

```
Failed to upgrade to websocket: websocket: request origin not allowed by Upgrader.CheckOrigin
GET /screen/ws -> 403
```

**原因**：1.4.0 为防跨站 WebSocket 劫持，要求 WS 的 `Origin` 与 `Host` 完全一致；
而同机反代（飞牛远程访问、cloudflared、nginx）会把 `Host` 改写成上游地址，导致永远不匹配。

**1.4.1 的策略**（`webservice/webmaster.go` 的 `allowedOrigin`）：

| 场景 | 结果 |
| --- | --- |
| 直接访问 `http://<NAS-IP>:8079` | ✅ 允许（Origin 与 Host 同主机） |
| 反代换端口（443/8080 → 8079，同主机名） | ✅ 允许 |
| 同机反代改写 Host（飞牛远程访问、cloudflared、本机 nginx） | ✅ 允许（来源是回环/本机网卡地址） |
| 其它机器上的网页发起的跨站 WS | ❌ 拒绝（防劫持） |
| 被拒绝时 | 日志打印实际的 `origin/host/peer`，并给出配置建议 |

可调环境变量（写在应用设置或 `cmd/main` 里）：

| 变量 | 作用 |
| --- | --- |
| `webscreen_allowed_origins` | 逗号分隔的可信 Origin 或主机名，例如 `https://webscreen.xxx.fnos.net` |
| `webscreen_allow_any_origin=1` | 完全关闭 Origin 校验（旧行为，不建议） |
| `webscreen_strict_origin=1` | 严格模式：连「同机反代」也不放行，必须显式 allowlist |
| `webscreen_trusted_proxies` | 逗号分隔 CIDR，信任其 `X-Forwarded-For`（默认不信任） |

> 临时规避（不升级也能用）：直接访问 `http://<NAS-IP>:8079` 即可正常投屏；
> 远程访问场景请升级到 1.4.1。

## 3.2 日志

| 文件 | 写入方 | 轮转 |
| --- | --- | --- |
| `$TRIM_PKGVAR/webscreen.log` | webscreen 服务（`-logfile` 参数） | ✅ 服务自身原地轮转：单文件 5 MiB 上限，超限保留尾部 1 MiB |
| `$TRIM_PKGVAR/info.log` | 生命周期脚本 | ✅ 启动/停止/升级时原地裁剪（同一套 5 MiB / 1 MiB 规则） |

- 轮转是**原地重写**（同一 inode），不会有「改了名但进程还在写旧文件」的丢日志问题。
- 排障顺序：`/healthz` 看状态与版本 → `/api/status` 看哪个组件异常 → `/api/diagnostics` 看错误与指标 → 再看日志。
- 启动成功与否**不再以 PID 判定**：`cmd/main start` 会轮询 `/healthz`（最多 20 秒），
  超时则说明启动失败并把最后 30 行日志写进 `info.log`。

## 3.3 Root 特权采集（实验性）

适用前提：Android 设备已 root（KernelSU / Magisk / APatch），且 **本机 adb shell** 已被授予 Root。
注意判据不是 `adb root`（user 版本通常不可用），而是 `adb shell su 1000 -c id` 能否返回 `uid=1000`。

1. WebScreen 打开该设备 → 工作台 → 高级设置 → **屏幕采集模式** → `Root 特权（实验性）` 或 `自动`
2. 抽屉里会显示 `Root：可用 / 特权采集：可用 / 当前模式`
3. 失败会**自动回退标准模式**并在页面提示原因

能力检查：`curl 'http://127.0.0.1:8079/api/device/capture-mode?device_id=<serial>'`

限制：默认关闭、按设备保存；特权模式不支持 UHID（触摸/键盘/剪贴板仍可用）；
不保证所有 Android 版本/ROM；不针对 DRM。详见 [`root-capture-feasibility.md`](root-capture-feasibility.md)。

## 3.4 远程访问（FN Connect / 反向代理）

通过 **飞牛 FN Connect** 远程访问时，流量只能走飞牛统一网关（HTTP + WebSocket），
WebRTC 媒体（UDP）无法穿透。因此 1.4.6 起改用 fnOS 官方推荐的接入方式：

1. **统一网关入口**：`app/ui/config` 注册
   `gatewayPrefix=/app/webscreen` + `gatewaySocket=webscreen.sock`，
   桌面入口 URL 变为 `/app/webscreen/`；
2. 后端同时监听 `$TRIM_APPDEST/webscreen.sock`（权限 0666），并剥掉网关不剥离的
   `/app/webscreen` 前缀；前端所有 URL 走 `<base>`，因此网关/直连两种访问方式都能用；
3. 网关已完成 fnOS 登录校验并注入 `X-Trim-Userid`，WebScreen 信任该头（仅 Unix socket
   监听器设置 `X-WS-Gateway` 标记，TCP 端口不可伪造），**FN Connect 下免二次 PIN 登录**；
4. 画面传输自动选择：局域网 WebRTC；远程/隧道环境下 WebRTC 失败会**自动回退 WebSocket**
   （WebCodecs 解码，**暂不支持音频**）。

访问方式：
- 局域网直连：`http://<NAS>:8079/console`（保持可用，走 TCP）
- FN Connect / 应用中心入口：`https://<fnconnect域名>/app/webscreen/`（走网关）

常见问题：如果 FN Connect 下一直"连接中/无画面"，看 `$TRIM_PKGVAR/webscreen.log`，
1.4.6 及更早会看到 `/screen/ws -> 403 ... origin host does not match Host`：
fnOS 网关把 Host 改写成 `localhost`，而浏览器 Origin 是 FN Connect 域名。
1.4.7 已修复（网关认证 + HTTPS 同源时放行 WebSocket），并会自动优先走 WebSocket 传输。

要求：浏览器需支持 WebCodecs（Chrome/Edge 等桌面浏览器），远程 HTTPS 地址满足安全上下文；
不支持时会给出明确提示，不会静默黑屏。升级到 1.4.6 后请在应用中心重新启动应用，
让 fnOS 读取新的网关入口配置。

## 4. 设备管理

统一由 `webservice/android/adbmanager.go`（ADB Manager）管理，USB 与 Wi-Fi 用同一套逻辑：

- **USB 自动发现**：插入数据线即被发现（adb server 枚举 `/dev/bus/usb`），无需填写 IP
- **设备标识**：以 **ADB serial** 为内部 ID；显示名优先用用户自定义名称，否则用自动识别的
  「厂商 + 型号」（如 `OnePlus GM1911`）
- **连接类型**：区分 `USB` / `WiFi`（来自 `adb devices -l` 的 `usb:` transport 与 `ip:port` 形态）
- **USB 优先**：同一台手机同时通过 USB 与 Wi-Fi 在线时，按**硬件序列号归并为一台设备**，
  优先使用 USB，无线地址保留为回退目标（USB 掉线后可用它恢复）
- **状态机**：`ONLINE` / `UNAUTHORIZED` / `OFFLINE` / `CONNECTING` / `DISCONNECTED` / `ERROR`
- **热插拔**：2 秒轮询；拔出 → `已断开`，插回 → 自动恢复；**一台设备异常不影响其它设备**
- **事件日志**：控制台底部「设备事件」（检测到设备 / 等待授权 / 已连接 / 已断开 / 重连），
  同时写入服务日志
- **改名 / 断开 / 重连**：设备卡片上的按钮；`UNAUTHORIZED` 的卡片会禁用投屏按钮并提示
  「请查看手机屏幕，点击『允许 USB 调试』」

### 无线接入

- 「无线配对」：输入手机的无线调试配对码（`adb pair`）
- 「连接设备」：输入 `ip:端口`（`adb connect`）
- 「连接设备」弹窗内还有 **USB 设备列表** 与 **「刷新并请求授权」** 按钮（见下节）

### RSA 授权（USB）

授权对话框**由手机侧弹出**：本应用启动时执行 `adb start-server`，我们的 adb 守护进程与手机的
`adbd` 握手；手机发现这把主机公钥未被授权 → 由 `adbd`/系统弹出「允许 USB 调试吗？」。
ADB 协议里没有「应用直接请求弹窗」的动作，**唯一触发方式就是重新发起一次未授权握手**，
这也正是「连接设备 → 刷新并请求授权」（`POST /api/adb/usb/rescan`，先 `adb reconnect device`，
兜底重启 adb server）的实现原理。

## 5. USB 权限如何处理

- 应用以 **root 运行**（`fnpack/config/privilege`），因此可直接访问 `/dev/bus/usb`——
  **不需要用户手动 `chmod` 设备节点**，也没有引入 udev 规则（避免改动系统配置）
- `cmd/install_callback` 会检测 `/dev/bus/usb` 是否存在并写入 `info.log`，缺失时提示只能走 Wi-Fi
- 随包提供 `adb`（来自 Android platform-tools），由 `cmd/main` 在启动时执行 `adb start-server`
- webscreen 通过 `utils.GetADBPath()` 依次查找 `./adb` → `PATH` → 下载，因此包内 adb 与
  webscreen 放在同一目录、并把该目录设为工作目录即可命中（无需改动上游代码）

## 6. 数据与日志

| 路径 | 内容 |
| --- | --- |
| `$TRIM_PKGVAR/devices.json` | 设备注册表：自定义名称、无线地址（升级保留） |
| `$TRIM_PKGVAR/info.log` | 应用生命周期日志（安装/启动/停止/异常） |
| `$TRIM_PKGVAR/webscreen.log` | webscreen 服务输出（Gin 路由、scrcpy、WebRTC） |
| `$TRIM_PKGVAR/app.pid` | 主进程 PID |
| `$TRIM_PKGVAR/adb-started-by-app` | 停止时是否需要关闭 adb server 的标记 |

## 7. 从源码构建

```bash
# 本机（NAS）构建：需要 Go 工具链
bash scripts/build-fpk.sh
# 产物：fnpack/webscreen.fpk
```

脚本做四件事：

1. `make ci` 编译 webscreen（linux/amd64，**必须先构建内嵌用的 `sdriver/linux/bin/recorder`**，
   该二进制被 `.gitignore` 忽略，直接 `go build` 会报 `pattern bin/recorder: no matching files found`）
2. 下载 Android platform-tools 并取出 `adb`（**仓库不提交该二进制**）
3. `scripts/make-fpk-icons.py` 生成 64/256 图标（上游只提供 SVG）
4. `fnpack-1.2.3-linux-amd64 build`

云编译：`.github/workflows/build-fpk.yml`（`push` / `pull_request` / `workflow_dispatch`），
产物为 artifact `WebScreen-fpk`。

**开发热更**（NAS 上无 root 时的快速迭代，正式交付仍走 fpk）：

```bash
# 1. 本地编译 linux/amd64 二进制
GOOS=linux GOARCH=amd64 make ci DIST_DIR=dist SUFFIX=-linux-amd64
# 2. 上传为名字叫 webscreen 的副本（远端名 = 本地文件名，--overwrite replace 覆盖）
cp dist/webscreen-linux-amd64 /tmp/hotfix/webscreen
trim-cli file upload /vol1/@appcenter/webscreen/bin /tmp/hotfix/webscreen --overwrite replace
# 3. 重启应用（cmd/main 每次启动都会 chmod +x，正好补齐执行位）
trim-cli app restart webscreen --yes
```

## 8. 已知限制

- 仅 **x86_64** NAS（包内二进制为 linux/amd64）
- 设备列表默认**隐藏**上游自带的「本机 Linux 桌面」条目（`sdriver/linux` 依赖可抓取的桌面，
  NAS 上不存在 → 一点投屏必然报 `Failed to connect to recorder after 5 seconds`）。
  想恢复上游行为：应用设置里加环境变量 `webscreen_hide_local_desktop=0`
- 已断开/离线的设备会**保留在列表**（便于线缆松动后重连），卡片上有「从列表移除」可清理残留记录
- **应用中心显示的版本号是安装时写入的**：热更二进制（见 §7）不会改变它。真实升级走应用中心界面
  （手动安装同名 fpk → 更新，或卸载时选「保留数据」后重装）；CLI 的 `install-fpk` 对已存在应用会拒绝
  （`10236 应用已存在`），`app update` 只认应用商店来源
- `H.265` 需要浏览器支持 HEVC（如 Safari）；Chrome/Chromium 的 WebRTC 不支持 H.265，
  服务端会**自动回退到 H.264 并提示**，不会像上游那样直接失败
- 随包 `adb` 来自 Google Android platform-tools，许可与归属见 `fnpack/app/bin/NOTICE.txt`
  （构建时下载，仓库不提交）
- 手机端 APK（本机 root 模式）不使用本应用的 ADB Manager，两者互不影响
- 多设备并发投屏的实际上限取决于 NAS 的 CPU/内存与网络（每路 WebRTC 都会持续编码与转发）

## 9. 许可与归属

- webscreen 本体：**AGPL-3.0**（版权归原作者）
- 内嵌 scrcpy-server：Apache-2.0
- WebRTC（pion）等依赖：各自许可
- Android platform-tools 的 `adb`：Google 的 Android SDK 许可（随包内容见 NOTICE.txt）
