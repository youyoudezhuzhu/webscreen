# 高级功能技术可行性验证：虚拟显示器 / 独立应用窗口 / 多窗口

> 目的：任务书第六节第 6.4 条要求「先完成技术可行性验证，再实施；不得为了多窗口功能破坏现有整屏投屏」。
> 本文是**验证报告**，不是承诺清单。所有结论都标注了证据来源；未经真机验证的部分明确标为「未验证」。
>
> 验证日期：2026-11-03
> 代码基线：1.4.0（内嵌 scrcpy-server 5.0.1）
> 证据来源：
> - 内嵌 jar `sdriver/scrcpy/bin/scrcpy-server-v5.0.1`（本地可核对）
> - scrcpy v5.0.1 服务端源码：`Options.java`、`ControlMessageReader.java`、`control/DeviceMessageWriter.java`
>   （https://github.com/Genymobile/scrcpy/tree/v5.0.1/server/src/main/java/com/genymobile/scrcpy）
> - scrcpy v5.0.1 官方文档 `doc/virtual-display.md`、`doc/video.md`
>   （https://github.com/Genymobile/scrcpy/blob/v5.0.1/doc/virtual-display.md）
> - 本仓库现状：`sdriver/scrcpy/driver.go`、`sdriver/scrcpy/config.go`

---

## 0. 结论速览

| 能力 | 服务端协议支持 | 本仓库现状 | 可行性 | 建议 |
|---|---|---|---|---|
| 虚拟显示器（new_display） | ✅ 完整支持 | ⚠️ 有实现但**参数写错**（把 FPS 当 DPI） | **高** | 立即修参数 + 补齐选项，默认关闭 |
| 指定应用启动（start_app） | ✅ 控制消息 TYPE_START_APP=16 | ❌ 未实现（常量存在，无发送代码） | **高** | 实现控制消息，随虚拟显示一起提供 |
| 捕获指定已存在显示（display_id） | ✅ 选项 `display_id` | ❌ 未支持 | **高** | 低优先级，可加 |
| 独立应用画面采集 | ✅ 虚拟显示 + start_app 组合 | ❌ | **中** | 属于上一项的 UI 化封装 |
| 多窗口**同时**运行 | ⚠️ 协议上每个 scrcpy 实例只支持 1 个 new_display | ❌ 架构是「一台设备一个 Agent」 | **中低** | 需多实例 Agent，属阶段 5b，不在本次实施 |
| 每个窗口独立输入 | ✅ scrcpy 按显示注入坐标 | ❌ | **中** | 依赖多实例，同 5b |
| 横竖屏独立控制 | ✅ 每实例 `capture_orientation` / `angle` | ❌ | **中** | 同上 |
| 后台窗口保活 | ✅ `keep_active` + `stay_awake` | ❌ | **中高** | 可随虚拟显示一起提供 |
| FLAG_SECURE 窗口采集 | ❌ 协议层无方案 | ❌ | **低** | 只能如实告知限制 + 检测提示 |

**核心判断**：
1. 「虚拟显示器 + 指定应用启动」是**确定可行**的，属于小改动、可开关、不影响整屏投屏 —— 建议实施。
2. 「多窗口同时运行」需要在现有单设备单 Agent 架构上增加「一设备多实例」的会话模型，改动面大、回归风险高 —— 本次**只做可行性验证与设计**，不实施，避免破坏基础版本。
3. 「FLAG_SECURE 兼容」在 Root + scrcpy 的范围内**没有通用方案**，不做虚假承诺。

---

## 1. 已核实的事实（含证据）

### 1.1 虚拟显示器的参数格式

`Options.java` 的 `parseNewDisplay()`（v5.0.1）：

```java
private static NewDisplay parseNewDisplay(String newDisplay) {
    // Possible inputs:
    //  - "" (empty string)
    //  - "<width>x<height>/<dpi>"
    //  - "<width>x<height>"
    //  - "/<dpi>"
    ...
    String[] tokens = newDisplay.split("/");
    Size size = !tokens[0].isEmpty() ? parseSize(tokens[0]) : null;
    int dpi = tokens.length >= 2 ? Integer.parseInt(tokens[1]) : 0;
    if (dpi < 0) throw new IllegalArgumentException("Invalid non-positive dpi");
    return new NewDisplay(size, dpi);
}
```

官方文档 `doc/virtual-display.md` 给出的用法：

```
scrcpy --new-display=1920x1080
scrcpy --new-display=1920x1080/420   # force 420 dpi
scrcpy --new-display                # use the main display size and density
scrcpy --new-display=/240           # use the main display size and 240 dpi
```

**本仓库的 bug（已确认）**：`sdriver/scrcpy/driver.go` 里写的是

```go
if config["new_display"] == "true" {
    options["new_display"] = fmt.Sprintf("%s/%d", config["resolution"], max_fps)
}
```

把 **max_fps 当成 dpi** 传下去了。`1080x2400` + 60fps 会变成 `1080x2400/60`（dpi=60，极小的逻辑密度，UI 会被放大到不可用）；
如果 `max_fps` 为空/0，则 `parseNewDisplay` 直接抛 `NumberFormatException`，scrcpy-server 启动失败。
→ 结论：**当前虚拟显示功能实际不可用**，任务书要求的「先验证再实施」在这里必须先把参数语义修正。

### 1.2 指定应用启动是控制消息，不是服务端选项

`ControlMessage.java`（v5.0.1）：

```java
public static final int TYPE_START_APP = 16;
public static final int TYPE_RESIZE_DISPLAY = 21;
public static final int TYPE_SCAN_FILE = 22;
...
public static ControlMessage createStartApp(String name) { ... }
```

`ControlMessageReader.java` 的解析：

```java
private ControlMessage parseStartApp() throws IOException {
    String name = parseString(1);      // ← 1 字节长度前缀 + UTF-8
    return ControlMessage.createStartApp(name);
}
private ControlMessage parseString(int sizeBytes) { return new String(parseByteArray(sizeBytes), UTF_8); }
private ControlMessage parseResizeDisplay() {
    int width = dis.readUnsignedShort();   // u16
    int height = dis.readUnsignedShort();  // u16
    ...
}
private ControlMessage parseScanFile() {
    String path = parseString();       // ← 4 字节长度前缀 + UTF-8
    ...
}
```

→ 结论：`--start-app` 在 scrcpy 客户端是「建立会话后再发一条 TYPE_START_APP 控制消息」。
本仓库 `sdriver/scrcpy/messages.go` 已有 `TYPE_START_APP = 16` 常量，但 `control.go` **没有发送实现**。
实现它只需要在控制通道写 `[16][len u8][utf8 package/activity]`，风险低。

### 1.3 其它相关服务端选项（均已在 5.0.1 `Options.java` 中确认存在）

| 选项 | 类型 | 作用 | 文档 |
|---|---|---|---|
| `display_id` | int | 采集指定已存在的显示（与 new_display 互斥） | `--display-id` |
| `flex_display` | bool | 虚拟显示随窗口大小自动调整 | `--flex-display` |
| `vd_system_decorations` | bool | 虚拟显示是否带系统装饰（状态栏等） | `--no-vd-system-decorations` |
| `vd_destroy_content` | bool | 退出时销毁虚拟显示内容 | `--no-vd-destroy-content` |
| `keep_active` | bool | 保持设备活跃（避免熄屏） | `--keep-active` |
| `capture_orientation` | string | `@<orientation>` 锁定采集方向 | `--capture-orientation` |
| `display_ime_policy` | string | 虚拟显示的输入法策略 | `--display-ime-policy` |
| `resize_display` | 控制消息 21 | 运行时改虚拟显示分辨率 | `--flex-display` 内部使用 |

### 1.4 多窗口：一个 scrcpy 实例只能一个虚拟显示

`Options.java`：

```java
if (options.newDisplay != null) {
    assert options.displayId == 0 : "Must not set both displayId and newDisplay";
    options.displayId = Device.DISPLAY_ID_NONE;
}
```

→ 一次 `app_process` 启动的 scrcpy-server 只创建一个虚拟显示、只输出一路视频。
「多窗口同时运行」= **每窗口一个 scrcpy-server 进程 + 一路 socket + 一个 Agent**。
这与本仓库「一台设备一个 DeviceBroadcaster/Agent」的模型冲突，需要：
- 会话键从 `deviceIdentifier` 扩展为 `deviceIdentifier + "#" + windowSlot`；
- 每个窗口独立的 scid/端口（本版已改为动态分配，见 §2）；
- 路由/前端把「一个设备多路流」建模；
- 设备侧资源上限（编码器实例数、内存）评估。

改动面大，且直接触碰整屏投屏主链路，**本次不实施**。

### 1.5 FLAG_SECURE：协议层无解

`doc/virtual-display.md` 与 `doc/video.md` 均未提供绕过 FLAG_SECURE 的能力；
Android 的 FLAG_SECURE 在窗口合成/采集层面生效，截屏、录屏、虚拟显示三条路径都会被置黑。
Root 环境下常见的「可行」做法是：
- 使用 Xposed/LSPosed 模块在目标进程内清除 FLAG_SECURE（**依赖具体模块与目标应用，不可通用**）；
- 或使用不存在于本项目的私有系统接口（不可移植、不建议）。

→ 结论：**不做「支持 FLAG_SECURE 采集」的承诺**。可以做的只有：
1. 检测到「大面积纯黑帧 + 设备有安全窗口」时给出提示「该应用可能启用了 FLAG_SECURE」；
2. 提供兼容性开关，但默认关闭，且说明其只影响虚拟显示/编码参数，不改变安全窗口行为；
3. 文档如实写明限制与适用 Android 版本。

---

## 2. 本仓库现状与已具备的前置条件

| 前置条件 | 状态 |
|---|---|
| 内嵌 scrcpy-server 5.0.1 | ✅ |
| 自定义 `new_display` / `resolution` 配置项 | ⚠️ 存在但语义错误 |
| 控制通道可发送任意消息 | ✅ `SendEvent` + `control.go` 的写入函数 |
| 每会话唯一 scid / 动态本地端口 | ✅ 本版已修（原固定 `00000000` / `27183`，多设备无法并发） |
| 会话生命周期与 Agent 重建 | ✅ 本版新增 supervisor |
| 设备操作 / 文件管理 HTTP API | 🚧 由设备操作工作流实现中（`/api/device/ops/*`、`/api/files/*`） |

---

## 3. 分阶段实施方案（建议）

### 阶段 5a（建议本次实施，风险低、可开关）

1. **修正 `new_display` 参数语义**
   - 新增配置项 `new_display_dpi`（默认 420），`new_display` 的值改为 `<resolution>[/<dpi>]`；
   - `max_fps` 不再参与该参数；
   - 未填 resolution 时传空串（= 使用主显示尺寸与密度）。
2. **实现 TYPE_START_APP 控制消息**（1 字节长度 + UTF-8），暴露为「启动应用」设备操作。
3. **补齐虚拟显示相关选项**：`flex_display`、`vd_system_decorations`、`vd_destroy_content`、`keep_active`。
4. **默认关闭**：`new_display` 默认 `false`，整屏投屏路径完全不受影响；开启后仍需保留「关闭并回到整屏」的入口。
5. **UI**：高级抽屉里作为「实验性」分组，明确标注需要重新建立会话、可能不支持某些应用。

### 阶段 5b（本次只出设计，不实施）

多窗口 = 多实例。需要：
- 新增 `WindowRegistry`（device → []windowSession），每窗口独立 Agent/Broadcaster；
- `deviceIdentifier` 改为 `deviceIdentifier#slot`；
- 前端工作台支持「同一设备多画面」分屏；
- 资源限制：单设备最多 2 个窗口（编码器实例有限，低端机 1 个就可能 OOM）；
- 逐窗口独立输入映射；
- 后台保活策略（`keep_active`、`stay_awake`、电源策略）。

风险：编码器资源竞争、内存、热插拔与重连复杂度成倍上升。**必须在阶段 5a 稳定运行一段时间后再评估。**

### 阶段 5c（不建议实施）

FLAG_SECURE 绕过：不做通用承诺，仅提供检测提示与文档说明。

---

## 4. 真机验证记录

测试机：Samsung SM-F731U，Android 16（USB ADB，R5CW7163HAM）。

| 项目 | 状态 | 证据 |
|---|---|---|
| `new_display` 参数解析 | ✅ 源码确认 | 见 §1.1 |
| 本仓库原 `new_display` 参数错误 | ✅ 源码确认 + 已修复 | `driver.go` 曾把 max_fps 当 dpi；现改为 `new_display_dpi`（默认 420） |
| 整屏串流基线 | ✅ **真机通过** | `video_frames=11 audio_frames=400 first_frame=31ms 522x1280 alive=true`（8s，静态画面按需出帧） |
| 虚拟显示真机出画面 | ✅ **真机通过** | 启动参数 `new_display=1280x720/320`；服务端日志 `New display: 1280x720/320 (id=5378)`；`video_frames=36 bytes=163182 first_frame=537ms size=1280x720 alive=true` |
| 指定应用启动（start_app） | ✅ **真机通过** | 服务端日志 `Starting app "设置" [com.android.settings] on display 5378`（随虚拟显示一起验证） |
| 控制通道 ACK_CLIPBOARD 解析 | ✅ **真机通过** | 连续两次 SET_CLIPBOARD（sequence=7/8）后 GET_CLIPBOARD 成功读回 `"webscreen-control-test2"`，控制通道未失步（修复前会永久阻塞） |
| `new_display` 不带分辨率（`/dpi` 形式） | ⚠️ 未真机验证 | 已按协议实现为 `/<dpi>`，需再跑一次真机确认 |
| 多窗口并发 | ⚠️ 未实现，未验证 | 需先完成 5b 架构改造 |
| FLAG_SECURE 实测 | ⚠️ 未验证 | 无通用方案，未做实验 |

> 验证方式：一个直接调用 `sdriver/scrcpy` 的临时 Go 程序（不经过 WebRTC），在真机上建立
> scrcpy 会话并统计视频/音频帧、验证控制消息往返；测试程序未提交进仓库。

> 说明：本表的「未验证」项均未在交付说明中写成「已支持」。

---

## 5. 许可证与合规

- scrcpy / QtScrcpy / stf / gnirehtet 均为 **Apache-2.0**，与本项目 AGPL-3.0 兼容；
- ws-scrcpy-web 为 **GPL-3.0-only**：可以借鉴思路，但**不复制其代码**，避免把 GPL 义务扩散到整个 WebScreen；
- 内嵌 `scrcpy-server`（Apache-2.0）需随包保留其 LICENSE 与源码链接（本仓库 `sdriver/scrcpy/bin/LICENSE` 已存在）；
- 新增虚拟显示相关代码是**本仓库自研**（按 scrcpy 协议规范实现），未复制第三方实现。
