# Root 特权屏幕采集：可行性验证与实现（实验性）

> 目标：在目标设备已通过 **KernelSU / Magisk / APatch 向 ADB 授予 Root** 的前提下，
> 通过现有 ADB 连接、**不安装任何手机端组件、不修改系统**，让 WebScreen 能采集
> 标准 scrcpy 无法采集的 **`FLAG_SECURE` 窗口**画面。
>
> 结论：**在 Android 16 真机上已实现并验证通过**（见 §6 实测记录）。
> 兼容性仅覆盖已测设备；其它 Android 版本 / ROM **未验证**，不宣称支持。

---

## 1. 一句话原理

`FLAG_SECURE` 的屏蔽发生在 **SurfaceFlinger 合成阶段**：安全图层只会被合成进
「**安全显示（secure display）**」。而 Android 系统只允许
**`callingUid == SYSTEM_UID (1000)`** 创建带 `VIRTUAL_DISPLAY_FLAG_SECURE` 的镜像虚拟显示
—— **root（uid 0）也不行**，因为 uid 0 并没有 `CAPTURE_SECURE_VIDEO_OUTPUT` 签名权限。

因此链路是：

```
adb shell su 1000 -c 'app_process ... scrcpy-server ... secure_capture=true'
        └─ uid 1000 (AID_SYSTEM)
             └─ VirtualDisplayConfig(flags = AUTO_MIRROR | SECURE, displayIdToMirror = 主显示)
                  └─ DisplayManagerGlobal.createVirtualDisplay(context="android", projection=null, cfg, cb, executor)
                       └─ system_server 创建安全镜像显示 → SurfaceFlinger 合成安全图层
                            └─ 编码进 scrcpy 视频流 → WebRTC → 浏览器
```

这与 [rscrcpy](https://github.com/Mr-Precise/rscrcpy) 的 `--root` 思路一致，但**不能直接照搬**：
rscrcpy 基于 scrcpy 3.3.2，用的是 `SurfaceControl.createDisplay(name, secure)`，
该隐藏 API **在 Android 16 上已不存在**（实测 `NoSuchMethodException`）。
我们提取其机制，在 WebScreen 内嵌的 **scrcpy 5.0.1** 上用新 API 重新实现。

---

## 2. 上游与本项目现状（审查结论）

| 项目 | 版本/基线 | Root 实现方式 | 对本次的意义 |
| --- | --- | --- | --- |
| 官方 scrcpy | 5.0.1（本仓库内嵌） | 无 root 模式；采集用 `DisplayManager.createVirtualDisplay`（**不带 flags**），回退 `SurfaceControl.createDisplay` | 标准模式；安全图层必然黑 |
| rscrcpy | scrcpy v3.3.2-root | 客户端 `adb shell su 1000 -c app_process ...`；服务端 `uid<2000` 时强制 `secure=true` 的 `createDisplay`；`FakeContext` 包名改 `android`；音频 uid 判断适配 | 机制来源；API 已过时，需重新适配 |
| scrcpy-root（RiggiG） | 早期 scrcpy | 同类「安全显示」思路 | 佐证机制，不直接使用 |
| scrcpy PR #4127 | 讨论 | 讨论 root/system uid 与显示权限的关系 | 佐证「root ≠ system uid ≠ 权限」 |

**AOSP 侧决定性证据**（`frameworks/base/services/core/java/com/android/server/display/DisplayManagerService.java`）：

```java
// 创建镜像虚拟显示（AUTO_MIRROR）需要媒体投影 / ADD_MIRROR_DISPLAY / CAPTURE_*_VIDEO_OUTPUT
if (callingUid != Process.SYSTEM_UID && (flags & VIRTUAL_DISPLAY_FLAG_AUTO_MIRROR) != 0) { ... }

// 安全显示：只有 SYSTEM_UID，或持有 CAPTURE_SECURE_VIDEO_OUTPUT 的调用者才能创建
if (callingUid != Process.SYSTEM_UID && (flags & VIRTUAL_DISPLAY_FLAG_SECURE) != 0) {
    if (!canProjectSecureVideo(projection) && !hasSecureVideoOutputPermission("createVirtualDisplayInternal")) {
        throw new SecurityException("Requires CAPTURE_SECURE_VIDEO_OUTPUT ...");
    }
}
```

`CAPTURE_SECURE_VIDEO_OUTPUT` 在 AOSP 中为 `protectionLevel="signature|role"`，
**root shell 无法持有**。因此「`su -c` 成功」不等于「能采安全图层」。

---

## 3. 改动范围

### 3.1 scrcpy-server（补丁，opt-in）

补丁文件：[`sdriver/scrcpy/patch/root-secure-capture.patch`](../../sdriver/scrcpy/patch/root-secure-capture.patch)（4 个文件，+105/−1 行）：

| 文件 | 改动 |
| --- | --- |
| `Options.java` | 新增服务端选项 `secure_capture=<bool>`（默认 false） |
| `ScreenCapture.java` | `secure_capture=true` 时改走安全镜像虚拟显示；异常转为可读错误 |
| `wrappers/DisplayManager.java` | 新增 `createSecureVirtualDisplay()`：反射构造 `VirtualDisplayConfig`（`AUTO_MIRROR｜SECURE` + `displayIdToMirror`），经 `DisplayManagerGlobal.createVirtualDisplay` 创建；提供具体 `VirtualDisplay.Callback` 与直接 Executor |
| `FakeContext.java` | uid 1000 时包名用 `android`（`DisplayManagerService` 会校验 packageName 与 uid 匹配） |

> 服务端 **版本字符串保持 `5.0.1`**，控制/视频/音频协议与标准模式完全一致；
> 不传 `secure_capture` 时行为与上游一致（标准模式零影响）。
>
> 构建完全可重复：`scripts/build-scrcpy-server.sh` 拉取**固定 tag v5.0.1** 源码 → 应用仓库内补丁 →
> 用 Android SDK（platform 36 + build-tools 36）的 `build_without_gradle.sh` 构建 →
> 覆盖 `sdriver/scrcpy/bin/scrcpy-server-v5.0.1`。不依赖任何不可追溯的预编译二进制。

### 3.2 Go 服务端

| 位置 | 改动 |
| --- | --- |
| `sdriver/scrcpy/config.go` | 设备配置新增 `capture_mode`：`standard`(默认) / `root` / `auto` |
| `sdriver/scrcpy/adb.go` | `ProbeSecureCapture()`（`su 1000 -c id` 为**唯一判据**，另取 SDK/SELinux）；`StartScrcpyServerAsSystem()` 用 `adb shell su 1000 -c '...'` 启动 |
| `sdriver/scrcpy/local.go` | APK 本机模式同样支持 `su 1000 -c` 启动与能力探测 |
| `sdriver/scrcpy/driver.go` | `root`：探测失败直接报错；`auto`：可用才启用，否则静默用标准；特权模式关闭 `CanUHID`（uid 1000 不在 `uhid` 组） |
| `streamAgent/agent.go` | 特权启动失败 → **自动回退标准模式**并通过数据通道通知浏览器（不中断会话） |
| `webservice/apiCaptureMode.go` | 新增 `GET/POST /api/device/capture-mode`（缓存 5 分钟，POST 强制重测）；`/api/diagnostics` 每台设备附带 `capture_mode` 能力 |
| `public/**` | 工作台「高级设置 → 屏幕采集模式」三档选择 + Root/特权可用性 + 当前模式/失败原因；能力可手动重测；配置按设备持久化（浏览器侧设备配置） |

### 3.3 安全边界

- **默认关闭**：`capture_mode` 默认 `standard`，不改变任何现有行为。
- **按设备启用**：配置随设备保存，不是全局开关。
- **零持久修改**：不装模块/APK、不改系统分区/framework/属性/SELinux；只临时 `su 1000` 起进程、
  临时 push scrcpy-server，会话结束清理进程与临时文件（`driver.Stop()` 按 scid 精确 kill）。
- 不降低 SELinux 级别，不安装 LSPosed，不修改目标应用。
- 安全画面只在会话内传输到已授权浏览器，服务端**不落盘、不上传**。
- **不针对 DRM/受保护缓冲区**：本功能仅解决 `FLAG_SECURE` 窗口的合成屏蔽；硬件 DRM 内容仍需 HDCP/安全缓冲，未实现也不承诺。

---

## 4. 三档采集模式

| 模式 | 行为 | 失败处理 |
| --- | --- | --- |
| `standard`（默认） | 原有 scrcpy 路径（server 以 shell uid 运行） | 与 1.4.x 完全一致 |
| `root` | 要求 `su 1000` 可用；server 以 AID_SYSTEM 启动并请求安全镜像显示 | 不可用/失败 → **回退标准模式**并提示原因 |
| `auto` | 探测到 uid 1000 可用才用特权，否则直接标准 | 静默回退，不打扰用户 |

---

## 5. 兼容性与限制（如实记录）

已测（**唯一验证环境**）：

| 项目 | 值 |
| --- | --- |
| 设备 | Samsung SM-F731U（One UI，Android **16** / SDK 36） |
| Root | KernelSU 3.3.0（`su` 位于 `/system/bin/su`），ADB 已获授权 |
| SELinux | **Permissive**（本机现状，未修改） |
| 结果 | `capture_mode=root` 可采集 PIN/Bouncer 界面；标准模式同界面全黑 |

未验证（**不宣称支持**）：

- Android 12 / 13 / 14 / 15 的虚拟显示 API 差异（`VirtualDisplayConfig` 字段/构造可能不同）。
- 其它 OEM / AOSP ROM；Samsung 之外的厂商可能对安全显示有额外限制。
- **SELinux Enforcing** 环境（本机为 Permissive；`su 1000` 域切换在不同 root 方案下可能不同）。
- 特权模式下的 UHID：uid 1000 不在 `uhid` 组，已主动禁用（触摸/键盘/剪贴板仍走控制通道）。
- DRM/受保护缓冲区内容（HDCP/secure buffers），明确不在本功能范围。
- 音频：Android 16 上特权模式音频可正常建立（Opus），其它版本未验证。

---

## 6. 实测记录（全部在本机真机完成）

测试环境：WebScreen 1.4.x + 内嵌补丁版 scrcpy-server；同一条 USB ADB 连接。

| 实验 | 命令/配置 | 结果 |
| --- | --- | --- |
| 基线：shell 截图 | `adb exec-out screencap -p` | PIN 界面 `dark_ratio=0.9999`（全黑） |
| root(uid 0) + 安全显示 | `su 0 -c` + `secure_capture=true` | `SecurityException: Requires CAPTURE_SECURE_VIDEO_OUTPUT` ✅ 证明 root 不够 |
| uid 1000 + 标准显示 | `su 1000` + `secure_capture=false` | `dark_ratio=0.9998`（仍黑）✅ 证明关键在 secure 标志 |
| uid 1000 + 安全显示 | `su 1000` + `secure_capture=true` | **`dark_ratio=0.0037, mean_luma=24.02`（画面正常）** |
| WebRTC 端到端（标准） | 浏览器 workbench，`capture_mode=standard` | 解码后 `mean_luma=0.03 / dark_ratio=0.9999`（黑） |
| WebRTC 端到端（特权） | 浏览器 workbench，`capture_mode=root` | 解码后 **`mean_luma=24.94 / dark_ratio=0.0021`（可见）** |
| 界面切换模式 | 工作台抽屉把 standard → root 并 Apply | 自动重建 Agent，画面由黑变可见，`Connected` 保持，无 JS 错误 |
| 能力探测 API | `GET /api/device/capture-mode` | `root_available=true, system_uid_available=true, secure_capture_supported=true, sdk=36, selinux=Permissive` |
| 音频（特权） | `audio=true` | Opus 连接建立，视频不受影响 |
| UHID（特权） | 能力 | `can_uhid=false`（按设计，避免 uid 1000 打开 `/dev/uhid` 失败杀死会话） |

> 验证画面内容为用户锁屏/PIN 界面，仅在内存中计算亮度/黑占比用于判定，**未保存、未展示、未上传**。

---

## 6.1 输入坐标映射（1.4.4 修复）

采集画面尺寸（例如 440×1080）通常小于设备真实分辨率（1080×2640）。scrcpy 的
`Controller` 依赖 `vdListener.onNewVirtualDisplay(displayId, PositionMapper)` 完成
「视频坐标 → 设备坐标」的缩放；若没有收到该通知，它会退回「No display, use the raw
coordinates」，把视频坐标原样当设备坐标注入。

首版安全显示分支创建完虚拟显示后**提前 `return`**，恰好跳过了这次通知，于是出现
「点屏幕底部、实际按在屏幕中下位置」。修复方式是：安全显示创建完成后不返回，继续走
原有的 `vdListener.onNewVirtualDisplay()` 注册流程（标准/安全两条路径共用）。

修复前后（真机日志，`capture_mode=root`，视频 440×1080、设备 1080×2640）：

| 客户端视频坐标 | 修复前注入 | 修复后注入 | 期望 |
| --- | --- | --- | --- |
| (220, 972) 底部 | (220, 972) → 屏幕 37% | **(540, 2376) → 90%** | 90% ✅ |
| (220, 540) 中间 | (220, 540) → 20% | **(540, 1320) → 50%** | 50% ✅ |
| (220, 108) 顶部 | (220, 108) → 4% | **(540, 264) → 10%** | 10% ✅ |

## 7. 使用方式

1. 在目标设备上通过 KernelSU / Magisk / APatch 给**本机 adb shell** 授予 Root
   （注意：**不是** `adb root`；`adb root` 在 user 版本上通常不可用，`adb shell su -c` 可用即可）。
2. WebScreen 打开该设备 → 工作台 → 高级设置 → **屏幕采集模式** →
   选择 `Root 特权（实验性）`（或 `自动`）→ 应用。
3. 抽屉内会显示 `Root：可用 · 特权采集：可用 · 当前模式：root`；
   若不可用会显示具体原因（如 `su is not available`）。
4. 失败时自动回退标准模式，并在页面提示原因；服务不会退出，其它设备不受影响。

排查：`GET /api/device/capture-mode?device_id=<serial>`（或 POST 强制重测）、`/api/diagnostics` 的
`devices[].capture_mode`、服务端日志中的 `capture mode ...` / `PRIVILEGED scrcpy server`。

---

## 8. 许可证与追溯

- scrcpy-server：**Apache-2.0**（Genymobile/scrcpy），本仓库 `sdriver/scrcpy/bin/LICENSE` 保留。
- WebScreen 补丁为本项目自研，随仓库一并以 AGPL-3.0 发布；补丁文件与构建脚本随源码提供。
- 内嵌二进制由 `scripts/build-scrcpy-server.sh` 从**固定 tag** 源码构建（CI 可复现）：
  `.github/workflows/build-scrcpy-server.yml`。
