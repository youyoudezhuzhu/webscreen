# WebScreen 前端审计报告（03-frontend）

- **审计对象**：`public/` 全部前端资源（3 个页面、20 个脚本、3 份样式，共约 6100 行）。
- **代码基线**：`fd319d3` 工作区（审计时 `public/` 无未提交改动；工作区其他目录存在他人未提交改动，不影响本报告结论）。
- **审计方式**：只读静态审计（逐文件阅读 + 跨端协议对照后端 Go 源码），**未在真机/浏览器运行时复现**；标注“需运行验证”的条目需要在真实设备上确认。
- **只读声明**：除本报告外，未修改任何仓库文件。

---

## 0. 结论摘要

| 级别 | 数量 | 含义 |
| --- | ---: | --- |
| P0 | 2 | 阻断核心流程，或可造成账号/管理面被接管的安全问题 |
| P1 | 8 | 严重功能缺陷、明显资源泄漏、主路径在某些部署下不可用 |
| P2 | 23 | 一般功能缺陷、体验/兼容性/可访问性问题 |
| P3 | 8 | 代码质量、死代码、设计一致性问题 |
| **合计** | **41** | |

总体判断：**当前前端是一个“能演示的原型”，还不是可维护的桌面级管理工作台。**

1. **无线设备串流在主路径上就是断的**：控制台把 `/api/device/list` 返回的数字型 `port` 原样写入 `device_port`，后端 `AgentConfig.DevicePort` 是 `string`，`ReadJSON` 直接失败（`console.js:93-94,506-507` vs `streamAgent/types.go:16`）。USB 设备端口为 0 时因 `|| '0'` 恰好变成字符串而“碰巧可用”，这会掩盖问题。
2. **没有任何连接生命周期管理**：`start()` 无幂等、不关旧 `RTCPeerConnection`/WebSocket、不清 `setInterval`，每点一次“重连”就多一份 PeerConnection、音频元素、统计定时器和浏览器→服务端的旧订阅（`connect.js:67,77-82,146-147,201`）。
3. **存储型 XSS**：设备名/型号/事件日志/重命名输入框全部通过 `innerHTML` 拼接，未转义（`console.js:287,856,869,1009`）。`auto_name` 来自设备自身的 `getprop ro.product.model`，是可被受控设备影响的字符串。
4. **坐标缓存会过期**：只在 `ResizeObserver` 尺寸变化或 `touchstart` 时刷新，窗口 resize 但视频元素尺寸不变时，鼠标点击整体偏移（`screen.js:10-84`）。
5. **三套视觉与三套交互**：控制台是 Material 3 + Tailwind 药丸按钮，投屏页是扁平深灰 8px 圆角，锁屏页是 Tailwind 蓝灰；没有设计 token、没有焦点态、没有 aria，离 Fluent 2 的“现代桌面工作台”有明显差距。

**最严重 5 项**：FE-01（无线串流阻断）、FE-02（存储型 XSS）、FE-03（连接/资源泄漏）、FE-04（无断线检测与重连）、FE-06（拖拽后触摸卡在 DOWN）。

---

## 1. 前端架构说明

### 1.1 页面结构

| 路由 | 入口文件 | 作用 | 加载的脚本 |
| --- | --- | --- | --- |
| `/console` | `public/console.html` | 设备列表、连接/配对、配置弹窗、设备事件 | `i18n.js`（同步）、`console.js`（defer）、Tailwind CDN、Material Symbols、Roboto |
| `/screen/:id` | `public/screen.html` | 单设备投屏工作台 | `i18n.js`、`ui.js`、`connect.js`、`fullscreen.js`、`screen.js`（均 defer），另静态加载 `capabilities/backlight.js`、`uhid_volume.js`、`buttons.js` |
| `/unlock` | `public/unlock.html` | PIN 解锁页 | `i18n.js`、`ui.js`（同步），Tailwind CDN |
| `/static/*` | — | 静态资源（`manifest.json`、`logo.svg`、capabilities） | — |
| `/` | 302 → `/console` | — | — |

> 路由与缓存策略见 `webservice/webmaster.go:100-170`（统一 `Cache-Control: no-cache`，因此升级后刷新可拿到新前端）。

页面之间没有共享模板、组件或构建步骤，三份 HTML 各自维护 `head`、viewport、主题、图标体系。

### 1.2 状态管理

没有框架、没有 store、没有事件总线；**状态由全局变量 + 三个 Web Storage 键 + 直接 DOM 操作组成**。

| 状态 | 位置 | 作用 |
| --- | --- | --- |
| `knownDevices` | `console.js:8` | `/api/device/list` 的设备快照 |
| `deviceConfigs` | `console.js:81` + `localStorage['webscreen_device_configs']` | 每台设备的串流参数 |
| `ignoredDevices` | `console.js:10` + `localStorage['webscreen_ignored_devices']` | 忽略列表 |
| `schemaCache` / `currentConfigSchema` / `currentUniversalSchema` | `console.js:492-494` | 配置表单 schema |
| `adbDeviceMap` | `console.js:818` | `/api/adb/devices` 快照 |
| `CONFIG` | `connect.js:4-58` + `sessionStorage['webscreen_device_configs_now']` | 投屏页唯一配置来源 |
| `window.cachedRect` | `screen.js:5-8` | 视频坐标缓存 |
| `window.ws` / `window.dataChannelOrdered` / `window.dataChannelUnordered` | `connect.js:97-98,146` | 信令与数据通道 |
| `window.isUHIDMouseEnabled` / `window.uhidKeyboardEnabled` | `screen.js:3` / `uhid_keyboard.js:10` | 输入模式互斥（只做到了部分互斥） |

后果：

- 同一份“设备配置”横跨 `localStorage → sessionStorage → URL path` 三个位置，刷新/新标签/直达 URL 行为不一致（见 FE-33）。
- 轮询时页面每 3 秒 `grid.innerHTML = ''` 全量重建，DOM 同时被当作视图和状态（`console.js:138-140`），卡片上的焦点/悬停状态会被重置（已打开的原生 `<dialog>` 不受影响）。
- 各 capability 脚本用 `window.*` 互相调用，没有注册/销毁契约（见 1.5）。

**配置下发是单向、一次性的**：

```
配置弹窗（schema 渲染） → saveDeviceConfig()
  → localStorage['webscreen_device_configs']（按设备 serial）
  → startStream() 读出 → finalConfig
  → sessionStorage['webscreen_device_configs_now']
  → location = /screen/<type>_<id>_<ip>_<port>
  → connect.js: CONFIG
  → WebSocket 首帧 JSON { ...CONFIG, sdp }
  → 服务端 AgentConfig.DriverConfig → scrcpy/linux 驱动
```

串流开始后没有第二条下发路径：改码率/编码器只能回控制台重新开始会话；这也是“编码器切换”在 UI 上不存在的根本原因（见 FE-15）。

### 1.3 WebRTC 信令流程（WS → SDP → DataChannel）

```
console.js:startStream()
  └─ sessionStorage['webscreen_device_configs_now'] = 最终配置
  └─ window.location = /screen/<type>_<id>_<ip>_<port>
        │
screen.html onload ──> connect.js:start()
  1. new RTCPeerConnection()
  2. addTransceiver(video/audio, recvonly)
  3. createDataChannel('control-ordered',  ordered:true)
     createDataChannel('control-unordered',ordered:false)
  4. createOffer → setLocalDescription → 等待 ICE gathering 完成（无 trickle、无超时）
  5. new WebSocket('/screen/ws')
       ──发送──> { ...CONFIG, sdp: localDescription.sdp }
       <──接收── { status:'ok', stage:'webrtc_init', sdp: answer }
  6. setRemoteDescription(answer)
       （服务端等待 PeerConnection connected，随后启动采集/编码）
       <──接收── { status:'ok', stage:'webrtc_metainfo', capabilities, media_meta }
  7. updateUIBasedOnCapabilities(caps)：按需 <script> 注入 capability
  8. setInterval(force_sync(pc), 1000)
  9. WS 此后只用于：请求关键帧（0x63）与服务端 ping/pong；没有 onclose/onerror/重连
```

关键代码：

```js
// public/static/connect.js:66-96
const pc = new RTCPeerConnection();
pc.addTransceiver('video', { direction: 'recvonly' });
pc.addTransceiver('audio', { direction: 'recvonly' });
const dataChannelOrdered = pc.createDataChannel("control-ordered", { ordered: true });
const dataChannelUnordered = pc.createDataChannel("control-unordered", { ordered: false });
```

```js
// public/static/connect.js:149-159
window.ws.onopen = () => {
    const config = { ...CONFIG, sdp: pc.localDescription.sdp };
    window.ws.send(JSON.stringify(config));
};
// 全文没有 window.ws.onclose / onerror；没有 pc.onconnectionstatechange
```

**二进制控制协议**（客户端 → 服务端，经 DataChannel；服务端 → 客户端经 unordered）：

| Type | 名称 | 通道 | 前端发送点 |
| --- | --- | --- | --- |
| `0x00` | 按键 | ordered | `keyboard.js:127`、`buttons.js:92` |
| `0x01` | Linux 鼠标（相对位移） | unordered | `linux_mouse.js:204` |
| `0x02` | 触摸（绝对像素） | unordered | `touch.js:214` |
| `0x03` | 滚轮 | unordered | `scroll.js:87` |
| `0x08/0x09` | 获取/设置剪贴板 | ordered | `clipboard.js:14-41` |
| `0x0B` | 旋转 | ordered | `buttons.js:86` |
| `0x0C/0x0D/0x0E` | UHID create/input/destroy | ordered（鼠标/手柄部分走 unordered） | `uhid_*.js` |
| `0x17` | 设备剪贴板 → 浏览器 | 接收 | `connect.js:104-117` |
| `0x64` | 服务端文本消息 → Toast | 接收 | `connect.js:118-122` |
| `0x63` | 请求关键帧 | WebSocket | `connect.js:208-209` |

设计上，**所有交互输入（键鼠、触摸、滚轮、剪贴板、UHID）都走 DataChannel；黑屏走 HTTP API，WebSocket 只承担一次 SDP 交换和关键帧请求**。这让控制时延较低，但也意味着“WS 断了”对输入/画面恢复没有任何降级处理。

`force_sync` 每秒读取 `inbound-rtp` 的 `jitterBufferDelay`，据此把 `video.playbackRate` 在 1.0/1.1 之间切换（`connect.js:247-298`）——这是一个隐藏的“追帧”逻辑，不展示给用户，也会影响音画同步（见 FE-20）。

### 1.4 capabilities 插件机制

`updateUIBasedOnCapabilities(caps)`（`connect.js:316-377`）根据服务端能力位做三件事：

1. 动态 `loadScript()` 注入 `linux_mouse/keyboard/touch/scroll/clipboard/uhid_*/keep_screen_on/backlight`；
2. 通过 `show('.feature-xxx')` 把 HTML 里内联 `display:none` 的按钮显出来；
3. 各脚本在 IIFE 内自注册 DOM 监听器，并直接读写 `window.dataChannel*`。

```js
// public/static/connect.js:334-341
if (caps.is_android) {
    await loadScript('/static/capabilities/keyboard.js');
    await loadScript('/static/capabilities/touch.js');
    await loadScript('/static/capabilities/scroll.js');
    await loadScript('/static/capabilities/buttons.js');
    show('.feature-android-buttons');
    show('.feature-control');
}
```

**这实际上是“条件加载脚本”，不是插件系统**：

- 没有能力清单、依赖声明、版本、enable/disable、dispose；
- 没有统一的错误 UI，`loadScript` 失败只在 console 打日志（`connect.js:344-346,354-356,366-368`）；
- 静态加载（`backlight/buttons/uhid_volume`，`screen.html:15-20`）与动态加载混用，同一脚本既可能被 `<script>` 加载又可能被 `loadScript` 检查，行为依赖加载顺序；
- 部分按钮在能力不支持时仍然可见（`backlight` 与 `uhid_volume` 是静态加载的）；
- 能力位 `can_control=false` 时连 `keep_screen_on.js` 都不会加载（`connect.js:325,371`），与“常亮属于浏览器行为”的预期不符。

### 1.5 i18n 机制

```js
// public/static/i18n.js:358-380
class I18n {
    constructor() {
        this.lang = localStorage.getItem('webscreen_lang') || navigator.language.slice(0, 2);
        if (!['en', 'zh', 'ja'].includes(this.lang)) this.lang = 'en';
    }
    setLang(lang) { this.lang = lang; localStorage.setItem('webscreen_lang', lang); this.apply(); }
    t(key, params = {}) { /* 当前语言 → en → key；str.replace 逐个占位符 */ }
}
const i18n = new I18n();
```

- 词典内嵌在 `i18n.js`，三种语言各约 112-115 个键。
- `apply()` 遍历 `[data-i18n]` 写 `textContent`、`[data-i18n-title]` 写 `title`。
- 语言持久化在 `localStorage.webscreen_lang`，语言按钮只在控制台、且只在 `md` 断点以上可见（`console.html:32`）。
- 问题：缺键（`device_ignored/device_unignored`）、日文缺键（`audio/control`）、中文缺 `audio_enable`；`t()` 的 `replace` 只替换第一个同名占位符；`setLang` 不更新 `<html lang>` 与 `document.title`；投屏页/锁屏页没有语言切换入口；大量动态字符串直接硬编码中文（见 FE-29）。

### 1.6 坐标与输入管线

```
mouse/touch event
   └─ getScreenCoordinates(clientX, clientY)          // touch.js:36-60、scroll.js:30-54（两份重复实现）
        ├─ window.cachedRect.VideoRect               // 元素 boundingClientRect
        ├─ window.cachedRect.ContentRect             // 扣除 letterbox 后的内容区域（相对元素）
        ├─ x = contentX / ContentRect.width  * video.videoWidth
        └─ 以“视频像素”写入 uint16 触摸包
   └─ sendDataChannelMessage(window.dataChannelUnordered, packet)
        └─ 服务端把 Width/Height 填成 MediaMeta 宽高，交给 scrcpy/linux 驱动
```

`screen.js:10-49` 的 `updateVideoCache()` 用 `videoWidth/videoHeight` 与元素宽高比计算 letterbox/pillarbox 的 `startX/startY`，**这块数学本身是对的**：

```js
if (elRatio > vidRatio) {          // pillarbox：左右黑边
    drawHeight = elHeight; drawWidth = drawHeight * vidRatio;
    startY = 0; startX = (elWidth - drawWidth) / 2;
} else {                           // letterbox：上下黑边
    drawWidth = elWidth; drawHeight = drawWidth / vidRatio;
    startX = 0; startY = (elHeight - drawHeight) / 2;
}
```

但缓存刷新策略有缺陷（FE-10），并且 `video_translate.js` 里的 OCR 覆盖层完全没有使用 `ContentRect`，一旦启用就会与视频错位（FE-35）。

**输入模式**：

| 模式 | 触发 | 行为 |
| --- | --- | --- |
| 触摸模式（默认） | 无 UHID | 鼠标左键 → 单指 DOWN/UP/MOVE；触摸事件 → 多指；滚轮 → `scroll.js` |
| Linux 鼠标模式 | `caps.is_linux` | `linux_mouse.js` 请求 Pointer Lock，发送相对位移；同时 `touch.js` 也被加载 |
| UHID 鼠标 | 点击 `#uhidToggleBtn` | `window.isUHIDMouseEnabled=true`，`touch.js` 的鼠标分支让位，`uhid_mouse.js` 发 HID 报告 |
| UHID 键盘 | 点击 `#uhidKeyboardToggleBtn` | `window.uhidKeyboardEnabled=true`，同时弹出虚拟键盘面板 |
| UHID 手柄 | 点击 `#uhidGamepadToggleBtn` | 显示虚拟手柄叠加层 |

模式切换只靠布尔量，没有互斥清理；滚轮/触摸存在未判模式的路径（FE-16、FE-17）。

### 1.7 刷新 / 断线 / 切网 / 页面隐藏的生命周期

| 场景 | 当前实际行为 | 结果 |
| --- | --- | --- |
| 浏览器刷新 | 页面重载，浏览器断开旧 WS/PC；同标签页 `sessionStorage` 保留配置；`backlight.js` 的 `beforeunload` 尝试恢复背光 | 通常能恢复；前端没有显式 `pc.close()`，服务端何时回收取决于其自身清理逻辑；黑屏崩溃时不恢复 |
| 点“重连”按钮 | `start()` 再次执行，新建 PC/WS/DC/audio/interval，旧对象既不关闭也不释放 | FE-03：资源泄漏、音频叠加、服务端旧订阅残留 |
| WS 被服务端关闭 | 没有 `ws.onclose/onerror`，只可能收到一条 error JSON 的 2 秒 Toast | FE-04：画面冻结、输入无效、无自动重连 |
| 切换 Wi-Fi/有线 | ICE `disconnected/failed`，没有 `restartIce()`、没有重建会话 | 与上一行相同；必须手动重连 |
| 页面隐藏/切后台 | 控制台轮询有 `visibilityState` 保护（好）；投屏页不明文暂停视频/音频/`force_sync` | 后台继续解码/耗电/耗流量；恢复可见后无补偿刷新 |
| 关闭标签页 | 没有 `pagehide/beforeunload` 清理；UHID 设备不发送 destroy；PC 只靠服务端超时回收 | 服务端短时残留编码/端口占用（FE-38） |
| 直达 `/screen/:id` 或新标签打开 | `CONFIG` 只读 `sessionStorage`/`?debug`，URL 里的 `:id` 从未被解析 | 无配置时提示“未找到设备配置”；有旧配置时可能串到上一台设备（FE-33） |

轮询频率：`console.js:1090-1092` 固定 **3000ms**，每次 `refreshDevices()` 发 2 个 GET（`/api/adb/devices`、`/api/adb/events?limit=30`），即每标签页约 **40 请求/分钟**；没有 `AbortController`、没有失败退避，慢响应会与下一次 tick 重叠。

---

## 2. 功能清单

状态说明：✅ 已实现正常 · ⚠️ 有缺陷 · 🟡 体验不足 · ❌ 未实现。

| # | 功能 | 入口/证据 | 状态 | 说明 |
| ---: | --- | --- | :---: | --- |
| 1 | 设备卡列表 | `console.js:138-362` | ⚠️ | 基础渲染正常；3 秒全量重建、无搜索/排序/筛选 |
| 2 | USB/无线/其他分组 | `console.js:316-361` | ✅ | 无线分组即使为空也显示，用于引导配对 |
| 3 | 手动刷新 | `console.html:41` → `fetchDevices` | ⚠️ | 失败分支引用未定义的 `MOCK_DEVICES`，页面会永久 spinner |
| 4 | 3 秒自动刷新 | `console.js:1090-1092` | ⚠️ | 只刷 ADB map，不刷 `/api/device/list`；请求可重叠；全量重绘 |
| 5 | 按 IP 连接 | `console.js:431-459` | ⚠️ | 无 IP/端口格式校验；错误吞成“API请求失败” |
| 6 | 无线配对 | `console.js:461-490` | ⚠️ | 配对成功后只回填 IP，不解释配对端口 ≠ 连接端口 |
| 7 | 忽略/取消忽略 | `console.js:40-54` | ⚠️ | i18n 键缺失，Toast 显示原始键名 `device_ignored` |
| 8 | 重命名/断开/重连/移除 | `console.js:927-1059` | ⚠️ | 名称未转义（XSS）；无 loading/防重复点击；断开无确认 |
| 9 | 设备配置弹窗（动态 schema） | `console.js:553-708` | ⚠️ | 无分组、无校验、加载中可点保存；失败文案硬编码英文 |
| 10 | 保存配置 | `console.js:710-767` | ⚠️ | boolean 在 `driver_config` 里存字符串、在顶层存布尔；数值全存字符串；`prune` 会误删 |
| 11 | 开始串流 | `console.js:496-525` | ⚠️ | 无线设备因 `device_port` 类型不匹配直接失败（P0） |
| 12 | 视频播放 | `screen.html:28`、`connect.js:70-83` | ✅ | 基础播放正常；`muted` + 独立音频元素 |
| 13 | 重连按钮 | `screen.html:37` | ⚠️ | 无幂等、无清理、无 loading/状态 |
| 14 | 断线自动重连 | — | ❌ | 无 WS close/ICE 失败处理 |
| 15 | 全屏 | `screen.html:43`、`fullscreen.js` | ⚠️ | iOS Safari 容器全屏支持不完整；失败无提示 |
| 16 | 音量/电源/返回/主页/菜单/旋转 | `buttons.js` | ⚠️ | “菜单”实际是 `APP_SWITCH(187)`；电源长按在失焦时可能卡键 |
| 17 | 黑屏（背光） | `screen.html:112`、`backlight.js` | ⚠️ | 请求失败才提示；崩溃/断网后设备可能停在黑屏 |
| 18 | 剪贴板 设备→浏览器 | `connect.js:104-117`、`clipboard.js:49` | ⚠️ | 无用户手势、非 HTTPS 静默失败；打开即读取设备剪贴板 |
| 19 | 剪贴板 浏览器→设备 | `clipboard.js:45-47` | ⚠️ | `readText()` 无 catch；无成功/失败反馈 |
| 20 | 触摸投屏（单指/多指） | `touch.js:131-198` | ⚠️ | 多指基本可用；多指 ID 取模会碰撞 |
| 21 | 鼠标（触摸模式） | `touch.js:80-126` | ⚠️ | 仅左键；拖出画面会卡 DOWN；无右键/中键 |
| 22 | 滚轮 | `scroll.js` | ⚠️ | UHID 模式下双发；`int16` 可溢出；灵敏度固定 30 |
| 23 | 物理键盘 | `keyboard.js` | ⚠️ | 无 meta/组合键；无失焦释放；浏览器快捷键冲突 |
| 24 | UHID 鼠标 | `uhid_mouse.js` | ⚠️ | 指针锁可能被 iframe 拒绝；滚轮双发；按键可能卡住 |
| 25 | UHID 键盘 | `uhid_keyboard.js` | ⚠️ | 全按键 `preventDefault`；无焦点；中文依赖设备 IME |
| 26 | 屏幕虚拟键盘 | `uhid_keyboard.js:273-505` | ⚠️ | 仅 UHID 开启时可唤起；无中文/长按重复/关闭按钮 |
| 27 | UHID 手柄 | `uhid_gamepad.js` | 🟡 | 触摸/鼠标事件混用；无 `touchcancel`；不可隐藏/缩放 |
| 28 | 音频 | `connect.js:77-82` | ⚠️ | 每次重连新增 `<audio>`，声音叠加；自动播放策略 |
| 29 | 画质/编码设置 | `console.js:553-593` | ⚠️ | 仅串流前生效；无预设/实时切换/统计；H.265 回退不同步 UI |
| 30 | 性能/网络状态展示 | `connect.js:247-298` | ❌ | 只偷偷调 `playbackRate`，无 FPS/码率/延迟显示 |
| 31 | 错误提示与重试 | 全局 | ⚠️ | 2-3 秒 Toast；无内联错误/重试；401 不跳登录 |
| 32 | 多语言 | `i18n.js`、`console.html:32` | ⚠️ | 缺键/漏翻；移动端入口隐藏；投屏/锁屏无切换 |
| 33 | 屏幕常亮 | `keep_screen_on.js` | ❌ | `requestWakeLock()` 从未被调用，功能完全不生效 |
| 34 | OCR 实时翻译 | `video_translate.js` | ❌ | 未加载（`screen.html:21-22` 注释）；坐标未扣黑边；翻译是 Mock |
| 35 | PIN 解锁 | `unlock.html` | ⚠️ | 异常响应会卡死；无重试入口；`alert()` 打断 |
| 36 | PWA/离线 | `manifest.json`、CDN | 🟡 | 无 Service Worker；仅 SVG 图标；离线时样式/图标失效 |
| 37 | 响应式/移动端 | `console.html`、`screen.css`、`unlock.html` | 🟡 | 控制台仅 Tailwind 断点；投屏/锁屏无断点；多处长屏裁切 |
| 38 | 可访问性 | 三个页面 | ❌ | 无 aria/role，无焦点态，禁用缩放，Toast 不播报 |

---

## 3. 问题清单

### 3.1 级别定义

- **P0**：阻断主流程或管理面可被接管；必须立即修复。
- **P1**：严重功能缺陷/资源泄漏/特定常见部署下主路径不可用。
- **P2**：一般功能缺陷、兼容性、体验、可访问性问题。
- **P3**：代码质量、死代码、设计一致性、可维护性问题。

---

### 3.2 P0

#### FE-01 · P0 · 无线设备串流必失败：`device_port` 数字 vs 后端 string

**位置**：`public/static/console.js:93-94, 506-507`；后端对照 `streamAgent/types.go:16`、`webservice/handleScreen.go:49-55`。

**证据**：

```js
// console.js:90-97  —— device 来自 /api/device/list，其 port 是 JSON number
deviceConfigs[serial] = {
    device_type: type,
    device_id: serial,
    device_ip: device.ip || '0',
    device_port: device.port || '0',   // 无线设备：5555/37261 等 number
    ...
};
```

```js
// console.js:503-510  —— 原样传给 sessionStorage，再经 WS JSON 发送
let finalConfig = {
    ...
    device_ip: config.device_ip || '0',
    device_port: config.device_port || '0',
    ...
};
```

```go
// streamAgent/types.go:12-20
type AgentConfig struct {
    DeviceType string `json:"device_type"`
    DeviceID   string `json:"device_id"`
    DeviceIP   string `json:"device_ip"`
    DevicePort string `json:"device_port"`   // ← 只接受字符串
    ...
}
```

```go
// webservice/handleScreen.go:49-55
config := sagent.AgentConfig{}
err = conn.ReadJSON(&config)
if err != nil {
    conn.WriteJSON(map[string]any{"status": "error", "message": err.Error(), "stage": "webrtc_init"})
    return
}
```

**影响**：`/api/device/list` 返回的 `DeviceInfo.Port` 是 `int`（`webservice/device.go:11-17`）。无线设备端口非 0，序列化后是 JSON number，`encoding/json` 无法解入 `string` 字段，握手在读取配置阶段就失败。用户看到的是 2 秒的 “Error from server: json: cannot unmarshal number…”（`connect.js:225-228`），视频永远黑屏。USB 设备因为 `device.port || '0'` 把 `0` 变成了字符串 `'0'`，反而“碰巧能用”，使该问题很容易被误判为“只有 Wi-Fi 不行”。

**建议**：前端统一 `String(config.device_port ?? '0')`；后端把 `DevicePort` 改为 `json.Number` 或做 `UnmarshalJSON` 兼容；在 `startStream` 前做一次 `typeof` 断言并给出可读错误。修复后补一条 Wi-Fi 设备端到端用例。

---

#### FE-02 · P0 · 设备名/事件日志/弹窗未转义 → 存储型 XSS

**位置**：`public/static/console.js:287, 292, 775-776, 856-857, 869, 1009-1010`；数据来源 `webservice/android/adbmanager.go:454-464`。

**证据**：

```js
// console.js:287  —— displayName = info.name || info.auto_name || device.name || serial
<h3 ... title="${serial}">${displayName}</h3>

// console.js:856-857  —— 事件日志
<span ...>${ev.time}</span>
<span ...>${ev.message}</span>

// console.js:869  —— 重命名输入框，initial 直接塞进 value 属性
<input id="dmPromptInput" value="${initial || ''}" placeholder="${placeholder || ''}">

// console.js:1009-1010  —— USB 设备列表
<span class="truncate text-gray-300">${d.name || d.auto_name || d.serial}</span>
```

```go
// webservice/android/adbmanager.go:454-456
manufacturer, _ := runADBTarget(serial, "shell", "getprop", "ro.product.manufacturer")
model, _ := runADBTarget(serial, "shell", "getprop", "ro.product.model")
name := strings.TrimSpace(strings.TrimSpace(manufacturer) + " " + strings.TrimSpace(model))
```

**影响**：设备名称最终来自受控设备的系统属性，事件消息里也会拼接 `DisplayName()`、`serial`、用户填写的无线地址（`adbmanager.go:363,384,408,509,523,565`）。任何能接入 ADB 的设备（或用户自己重命名）都可以写入 `<img src=x onerror=...>`，在管理员打开控制台时执行任意 JS。结合以下事实，危害被放大：

- 页面同源可调用全部 `/api/adb/*` 管理接口；
- 虽然 Cookie 是 `HttpOnly`，但 `unlock.html:236` 又把 JWT 写进了 JS 可读的 `localStorage.token`；
- `dmPrompt` 的属性注入还允许 `" autofocus onfocus=...` 这类绕过文本节点的载荷。

**建议**：引入 `escapeHtml()` 统一转义，或彻底改成 `textContent`/`document.createElement` 构建；属性值用 `setAttribute`；所有事件消息在服务端也做 HTML 转义（纵深防御）；加 CSP（禁止 `unsafe-inline` 需要先移除内联 `onclick`）；删除 `localStorage.token`。

---

### 3.3 P1

#### FE-03 · P1 · `start()` 可重复进入，PeerConnection/WS/音频/定时器全部泄漏

**位置**：`public/static/connect.js:67, 77-82, 97-98, 146-147, 201`；`public/screen.html:37, 179-181`。

**证据**：

```js
// screen.html:37 / 179-181  —— 页面加载自动 start，按钮还能反复 start
<button onclick="start()" class="control-btn primary" ...>
window.onload = () => { start() }
```

```js
// connect.js:67, 77-82, 146, 201
const pc = new RTCPeerConnection();
...
} else if (event.track.kind === 'audio') {
    const audioEl = document.createElement('audio');
    audioEl.srcObject = event.streams[0];
    audioEl.autoplay = true;
    document.body.appendChild(audioEl);     // 永不 remove
}
...
window.ws = new WebSocket(wsUrl);           // 旧 ws 不 close，直接被覆盖
...
setInterval(() => force_sync(pc), 1000);    // 永不 clear
```

**影响**：

- 每次点击“重连”或页面 `onload` 与按钮叠加触发，都会新建一个 PC、两个 DataChannel、一个 WebSocket、一个 `<audio>` 和每秒一次 `getStats()` 的定时器；
- 旧 PC 被旧 WS 的 `onmessage` 闭包和 `force_sync` 定时器持续引用，无法 GC；
- 旧音频元素继续播放同一路音频，出现回声/叠加；
- 旧 PC 仍保持连接，服务端是否回收取决于其自身逻辑（前端没有任何显式关闭）；在回收之前，旧订阅会继续推流，造成带宽/CPU 翻倍，`MAX_CLIENTS_PER_DEVICE=4` 也会更快被耗尽。

**建议**：加 `isStarting` 幂等锁；把 `pc/ws/audio/interval` 收进一个 `session` 对象；重连前（或 `beforeunload`）依次 `clearInterval`、`audio.remove()`、`ws.close()`、`pc.close()`；连接按钮加 loading/disabled；`start()` 外层 `try/catch`。

---

#### FE-04 · P1 · 断线/服务端关闭无检测、无自动重连、无状态恢复

**位置**：`public/static/connect.js:146-160, 225-233`；服务端关闭逻辑 `webservice/handleScreen.go:129-132,203-216`。

**证据**：

```js
// connect.js：设置了 onopen/onmessage，但没有 onclose/onerror
window.ws = new WebSocket(wsUrl);
window.ws.onopen = () => { ... };
window.ws.onmessage = async (event) => { ... };
// 全文无 ws.onclose / ws.onerror / pc.onconnectionstatechange / video.onstalled
```

```go
// handleScreen.go:129-132  —— 服务端 PC 失败时会主动关闭 WS
case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
    conn.WriteJSON(map[string]any{"status": "error", "message": "Peer connection failed or closed", "stage": "webrtc_connection"})
    return
```

**影响**：切换 Wi-Fi/有线、NAS 重启、反向代理空闲回收、设备端 scrcpy 退出时，前端只会得到一条 2 秒 Toast（如果收到 error 帧），画面冻结、输入继续发但无人消费；没有“连接已断开/正在重连”的持续状态、没有指数退避重连、没有恢复后重新拉关键帧。用户只能自己点重连，而重连又会触发 FE-03 的泄漏。

**建议**：监听 `ws.onclose/onerror`、`pc.onconnectionstatechange`、`pc.oniceconnectionstatechange`；实现有上限的指数退避重连（先 `pc.restartIce()`，失败再重建会话）；在视频上覆盖“连接中断/重试中”状态层与手动重试按钮；WS 增加应用层心跳或依赖服务端 20 秒 ping 的 pong 超时判定。

---

#### FE-05 · P1 · 控制台 API 失败后引用未定义的 `MOCK_DEVICES`，永久 spinner

**位置**：`public/static/console.js:366-429`（尤其 `418-428`），初始化 `1096-1098`。

**证据**：

```js
} catch (error) {
    console.warn('Using mock data because fetch failed:', error);
    // Fallback to Mock Data for UI Preview
    setTimeout(() => {
        knownDevices = MOCK_DEVICES;          // ← 全仓库无定义
        knownDevices.forEach(d => ensureDeviceConfig(d));
        renderDeviceList();
        showToast(i18n.t('call_api_failed'), 'info');
    }, 800);
}
```

**影响**：`/api/device/list` 返回 500、401（PIN 过期）、网络失败时，`fetchDevices()` 先在第 369-374 行把网格清成 spinner；800ms 后 `ReferenceError: MOCK_DEVICES is not defined` 在 `setTimeout` 中抛出，`renderDeviceList()` 与 Toast 都不会执行。控制台就永远停在“正在扫描设备...”，除了刷新（会再次循环）没有任何恢复路径。401 场景尤其常见：Cookie 2 小时后过期，页面既不跳 `/unlock`，也不提示重新登录。

**建议**：删除 mock 分支或补上真实 mock 数据；在 `catch` 中渲染错误态（图标 + 错误原因 + “重试”按钮 + “去登录”）；统一 `fetch` 包装器处理 401 → `location.href='/unlock'`；不要在刷新时清空现有列表（改为骨架/局部 loading）。

---

#### FE-06 · P1 · 鼠标拖出视频区域后，设备端触摸点卡在 DOWN

**位置**：`public/static/capabilities/touch.js:91-126`。

**证据**：

```js
remoteVideo.addEventListener('mouseup', (event) => { ... });   // 只绑在 video 上

// 处理鼠标移出视频区域后释放的情况
remoteVideo.addEventListener('mouseleave', (event) => {
    if (document.pointerLockElement === remoteVideo) return;
    if (activeMousePointer !== null && event.buttons !== 1) {   // ← 条件反了
        ...
        sendTouchEvent(TOUCH_ACTION_UP, 0, coords.x, coords.y);
        activeMousePointer = null;
    }
});
```

**影响**：按住左键从视频里拖到控制栏/窗口外再松开时：

1. `mouseleave` 触发时 `buttons === 1`，条件不成立，不发 UP；
2. 在视频外松开的 `mouseup` 不会冒泡到 `remoteVideo`（监听只在 video 上），也不会发 UP；
3. `activeMousePointer` 保持 `0`，设备端一直认为手指按住，后续表现为长按/拖拽/选中异常，直到用户再点一次视频产生新的 DOWN/UP 才恢复。

同一段代码还有第二个问题：即使补发 UP，使用的是被 `clamp` 到视频边缘的坐标（`touch.js:56-57`），会把“抬起”变成一次额外的滑到边缘。

**建议**：把 `mouseup`/`pointerup` 挂到 `window`/`document`；`mouseleave` 在 `buttons === 1` 时必须发 UP（并用最后一次有效坐标，而不是 clamp 后的边缘坐标）；同时处理 `blur`、`visibilitychange`、`pointercancel`；用 Pointer Events 统一鼠标/触摸。

---

#### FE-07 · P1 · “屏幕常亮”功能完全不生效

**位置**：`public/static/capabilities/keep_screen_on.js:3-36`。

**证据**：

```js
let wakeLock = null;

async function requestWakeLock() {
    wakeLock = await navigator.wakeLock.request('screen');
    ...
}

document.addEventListener('visibilitychange', () => {
    if (wakeLock !== null && document.visibilityState === 'visible') {  // 永远为 false
        requestWakeLock();
    }
    else if (wakeLock !== null && document.visibilityState === 'hidden') {
        releaseWakeLock();
    }
});
```

**影响**：文件内没有任何地方在初始化时调用 `requestWakeLock()`；而唯一调用点的前置条件又要求 `wakeLock !== null`，形成死锁。`keep_screen_on.js` 会被 `connect.js:371` 加载，但功能 100% 不生效，投屏时手机仍会按系统超时熄屏。除此之外，Wake Lock API 只在安全上下文（HTTPS/localhost）可用，本产品常用 `http://NAS_IP` 访问，即便修复调用也会失败，需要提示。

**建议**：初始化直接 `requestWakeLock()`；`visibilitychange` 改为“visible 且 wakeLock 为空 → 申请，hidden → 释放”；失败时在 UI 上提示“当前浏览器/非 HTTPS 不支持屏幕常亮”；页面卸载释放。

---

#### FE-08 · P1 · 解锁页在服务端异常响应后永久卡在“正在验证”

**位置**：`public/unlock.html:204-263`。

**证据**：

```js
async function submitPin() {
    isProcessing = true;
    setStatus(i18n.t("unlock_now_verifying"));
    try {
        const response = await fetch(API_URL, {...});
        data = await response.json();
        handleResponse(data);
    } catch (error) { ... isProcessing = false; }
}

function handleResponse(data) {
    switch (data.result) {
        case "success": ...
        case "failed": ...
        case "error":
            updateDots();
            shakeScreen();
            showToast(data.message);      // ← 没有复位 currentPin / isProcessing
            break;
    }
}
```

**影响**：服务端对非法请求返回 `{"result":"error"}`（`webservice/handleUnlock.go:37-40`），或 token 生成失败返回 `{"error":...}`（没有 `result` 字段）时，`switch` 什么都不复位：`isProcessing` 保持 `true`，`addPin()`/`deletePin()` 全部 `return`，用户既不能重试也不能删数字，只能刷新页面。此外 `currentPin` 仍保留旧值，刷新前状态不一致。

**建议**：把 `isProcessing` 复位放到 `finally`；`default`/`error` 分支清空 PIN、恢复提示与键盘；HTTP 非 2xx 单独处理并显示服务端 message；增加“重试”按钮/自动聚焦。

---

#### FE-09 · P1 · 控制台/锁屏强依赖公网 CDN，内网/离线部署下主界面不可用

**位置**：`public/console.html:10-14`；`public/unlock.html:8`。

**证据**：

```html
<!-- console.html -->
<script src="https://cdn.tailwindcss.com"></script>
<link href="https://fonts.googleapis.com/icon?family=Material+Symbols+Rounded" rel="stylesheet">
<link href="https://fonts.googleapis.com/css2?family=Roboto:wght@400;500;700&display=swap" rel="stylesheet">
```

```html
<!-- unlock.html -->
<script src="https://cdn.tailwindcss.com"></script>
```

**影响**：WebScreen 主要部署在 NAS/局域网（fnOS、Docker、Android APK 内嵌）。在无外网、DNS 被拦、或仅放行局域网的场景：

- 控制台几乎所有布局/间距/颜色都来自 Tailwind 原子类，`console.css` 只定义了少量变量和 `.card/.md-input/.md-switch/.toast`，没有等价布局；页面会退化成无样式的纵向堆叠；
- Material Symbols 是 ligature 字体，失败后按钮里显示 `devices`、`refresh`、`smartphone` 等原始文本；
- `cdn.tailwindcss.com` 是官方明确不建议用于生产的 JIT 运行时，且没有 SRI，供应链被劫持即等于控制台被接管；
- 锁屏页同样依赖 Tailwind（数字键盘/遮罩布局），只靠 `lock.css` 不足以维持可用布局。

**建议**：改为构建期生成/自托管 CSS（Tailwind CLI 或预生成静态 CSS），字体与图标打包到 `/static`；引入 CSP 与 `font-src 'self'`；锁屏页单独提供不依赖 CSS 的兜底布局。

---

#### FE-10 · P1 · 视频坐标缓存只在“尺寸变化”时刷新，窗口 resize 后鼠标点击整体偏移

**位置**：`public/static/screen.js:10-49, 55-84`；`public/static/capabilities/touch.js:36-42, 91-114`；`public/static/capabilities/scroll.js:30-36`。

**证据**：

```js
// screen.js:59-70  —— 只监听元素尺寸变化
const observer = new ResizeObserver(entries => { ... updateVideoCache(); ... });
observer.observe(remoteVideo);

// screen.js:78-84  —— 能覆盖“窗口 resize/位置变化”的监听被注释掉了
// remoteVideo.addEventListener('loadedmetadata', updateVideoCache);
// window.addEventListener('resize', ()=> { setTimeout(() => { updateVideoCache(); }, 500); });
```

```js
// touch.js:38-42  —— 只有缓存为 null 才刷新；而 mouse 分支从不主动刷新
if (!window.cachedRect.VideoRect) {
    if (!updateVideoCache()) return null;
}
```

**影响**：`#remoteVideo` 的 CSS 是 `max-width:100%; max-height:100%`（`screen.css:29-35`）。当视频固有尺寸小于容器（低分辨率手机、大屏桌面、720p 流）时，窗口变宽/变高只会改变视频元素的**居中位置**，不改变其尺寸，`ResizeObserver` 不触发，`cachedRect.VideoRect.left/top` 保持旧值。之后所有鼠标点击/滚轮都会整体偏移（偏移量 = 位置变化量），且只有触摸 `touchstart` 会刷新缓存——桌面鼠标用户没有这个机会，只能靠全屏切换或刷新恢复。触屏用户也会在 resize 后的 100ms 防抖窗口内点到错误位置。

**建议**：在 `window.resize`（防抖 100ms）、`fullscreenchange`、`scroll`（如有）以及 `ResizeObserver` 中统一调用 `updateVideoCache()`；更稳妥的是每次指针事件用 `getBoundingClientRect()` 计算（有性能顾虑时用 rAF 节流缓存）；把 `VideoRect` 与 `ContentRect` 合并成一个“如何把 client 坐标映射到视频像素”的纯函数，touch/scroll 共用。

---

### 3.4 P2

以下 23 项均为 **P2**。

| 编号 | 位置（文件:行） | 描述与影响 | 建议 |
| --- | --- | --- | --- |
| FE-11 | `public/screen.html:155-177`；`public/static/capabilities/buttons.js:1,86-91` | **自动旋转必抛 `ReferenceError`**：`checkOrientation` 调用 `createRotatePacket()`/`sendButtonEvent()`，但两者定义在 `buttons.js` 的 IIFE 内，未挂到 `window`。`resize` 防抖 1 秒后异常被 setTimeout 吞掉，功能静默失效。即使导出，这段逻辑会因“浏览器窗口是横屏”而主动旋转竖屏设备，且每次 resize 都可能重复发送旋转；`window.MANNUAL_ROTATE` 在手动旋转后永久为 true，自动旋转从此关闭。 | 改为 `window.createRotatePacket=...` 并封装 `window.requestRotate()`；旋转应由用户显式触发，不在 resize 时自动改设备方向；`MANNUAL_ROTATE` 改为带时间窗的抑制标志或直接删除。 |
| FE-12 | `public/static/console.js:138-140, 1062-1093` | **3 秒轮询 + 全量 DOM 重建**：`refreshDevices()` 每次 `loadADBDevices()` + `renderDeviceList()` + `loadADBEvents()`，`renderDeviceList` 先 `grid.innerHTML=''` 再重建所有卡片。导致：键盘焦点每 3 秒丢失；hover/过渡闪烁；用户点击瞬间按钮被替换可能丢点击；无 `AbortController`，慢请求会重叠；失败无退避；只更新 ADB map，不重新拉 `/api/device/list`，新设备仍要手动刷新才出现。每标签页约 40 请求/分钟。 | 改为有变化的增量更新（按 serial diff，复用节点）；`setTimeout` 链 + `AbortController` + 指数退避；把 `/api/device/list` 纳入轮询或改用 WebSocket 推送；隐藏时暂停并在可见时立即刷新一次。 |
| FE-13 | `public/static/console.js:86-112, 411-413`；`webservice/android/adbmanager.go:344` | **配置会被 prune 误删 & 首次生成后不更新**：`pruneDeviceConfigs` 删除所有不在当前 `/api/device/list` 返回列表中的配置；设备被“USB/无线归并”时旧 serial 会被删除（`adbmanager.go:344`），被移除、或被 `HideLocalDesktop` 隐藏时，用户保存的码率/编码设置随之丢失。`ensureDeviceConfig` 只在首次创建时写入 `ip/port`，之后无线地址/端口变化不会同步（旧端口残留）。 | `prune` 改为“标记 + 过期清理”或只清理明确删除的设备；用版本号/最后在线时间；`ensureDeviceConfig` 每次用最新 `ip/port` 更新但保留 `driver_config`；配置最好存服务端。 |
| FE-14 | `public/static/console.js:124-134, 541-551, 553-593, 710-767`；`console.html:196-198` | **配置弹窗状态与校验问题**：schema 还在加载时“保存设置”可点击，`saveDeviceConfig` 会把空表单当结果、关闭弹窗并 Toast“配置已保存”；Esc 原生关闭不会走 `closeModal`，`activeConfigSerial`/schema 残留；`parseBitrate` 定义了却从未使用，码率可填任意字符串；`driver_config` 的 boolean 存 `'true'/'false'` 字符串、顶层 `av_sync` 存布尔，同一表单两种类型；无分组/高级折叠，`group` 字段若存在也被忽略；失败文案硬编码英文。 | 保存按钮在 schema loading 时禁用；监听 `dialog` 的 `close` 事件清理状态；加字段级校验（码率/端口/分辨率范围）与错误提示；统一 bool 存储类型；按 schema 的 group/order 渲染分区；翻译错误文案。 |
| FE-15 | `public/static/console.js:553-593`；`public/static/connect.js:194-219`；`webservice/handleScreen.go:63-71,153-155` | **画质/编码设置只能在串流前生效**：没有会话内画质菜单、没有“流畅/标准/高清”预设、没有 FPS/码率/延迟 HUD、没有自适应码率。H.265 在 Chrome 会被服务端静默降级为 H.264，并通过英文 `Notify` 显示 3 秒 Toast（`showToast(textMsg, 3000)`），但控制台 UI 仍显示用户选的 H.265，用户无法判断实际编码器。 | 投屏页增加“画质”抽屉（码率/FPS/编码），通过 DataChannel 或重建会话应用；增加会话 HUD（codec/fps/bitrate/rtt/dropped）；服务端把 fallback 作为结构化字段返回，前端更新 UI 并本地化。 |
| FE-16 | `public/static/capabilities/scroll.js:84, 100-101`；`public/static/capabilities/uhid_mouse.js:190-201` | **滚轮双发与溢出**：`scroll.js` 在 `remoteVideo` 上监听 wheel，`uhid_mouse.js` 也在同一元素监听；UHID 分支的 `stopPropagation()` 不能阻止同一元素上的另一个 listener（需要 `stopImmediatePropagation` 或统一入口），UHID 模式下一次滚动会同时发 scrcpy scroll 和 UHID HID wheel。`SCROLL_SCALE=30` 且 `setInt16`，触控板一次大 delta（如 1200）或一帧内多次累积可超过 32767 后回绕成反向滚动。 | 滚轮只保留一个入口，根据 `isUHIDMouseEnabled` 分流；对 delta 做像素→刻度归一化并 clamp 到 int16；灵敏度做成设置项。 |
| FE-17 | `public/static/capabilities/touch.js:80-89, 137, 131-198` | **触摸模式输入覆盖不全 / 模式互斥不完整**：只处理 `button===0`；右键/中键在触摸模式下完全无效，也没有 scrcpy 常见的“双指点按=右键”；没有拦截 `contextmenu`，移动端长按会弹浏览器/系统菜单并打断长按；多指 `pointerId = touch.identifier % 10`，identifier 为 10 和 0 的两根手指会映射到同一 pointerId，第二根 DOWN 覆盖第一根；**UHID 鼠标开启后 `touchstart/touchmove/touchend` 仍未检查 `isUHIDMouseEnabled`**，触屏会同时发绝对触摸与相对鼠标；双击依赖原生两次 tap，未做显式处理。 | 增加右键映射（双指点按或长按菜单）、`contextmenu` 抑制与自定义菜单；pointerId 用空闲槽位分配而不是取模；补齐 `touchcancel`/`blur` 的 UP。 |
| FE-18 | `public/static/capabilities/keyboard.js:78-134` | **标准键盘缺组合键与失焦释放**：按键包只有 `Type/Action/KeyCode` 4 字节，没有 scrcpy 的 `metaState`/`repeat`；Ctrl/Shift/Alt 只作为独立按键码发送，缺少 `metaState`，`Ctrl+C`、`Shift+A` 等组合键/大写符号能否生效取决于设备输入栈，无法保证。`keyup` 没有在失焦/页面隐藏时补发，长按 Shift 后 Alt+Tab 会让设备端一直按住 Shift；`keydown` 的 INPUT/TEXTAREA 过滤没有同步到 `keyup`，会在输入框外发多余 UP；浏览器自己的 Ctrl+W/Ctrl+R 等快捷键也未按需拦截。 | 按 scrcpy 协议补 `metaState` 与 `repeat`；用 `getModifierState` 组装；`blur`/`visibilitychange` 释放所有按下的键；区分“输入框内”和“投屏控制”两种键盘路由；给用户“浏览器快捷键 vs 设备快捷键”的说明。 |
| FE-19 | `public/static/capabilities/uhid_keyboard.js:104-138` | **UHID 键盘拦截所有按键且没有可发现状态**：开启后 `keydown` 对所有键 `preventDefault()`，F5/Ctrl+R/Ctrl+Shift+I/Ctrl+W 全部失效；用户只能再点侧栏同一个图标才能退出，而该图标只有 hover title，移动端没有 tooltip。没有“键盘已接管”的持续提示，误开后会以为浏览器坏了。 | 只拦截映射表内且非浏览器保留组合的按键；提供显式“退出 UHID 键盘”浮层/快捷键（如 Esc 两次）；按钮加 active 文案/徽标。 |
| FE-20 | `public/static/connect.js:77-82, 201, 244-298` | **音频元素累积 + 全局统计状态 + 1.1 倍速追帧**：每次 `start()` 都 `document.body.appendChild(audioEl)` 且从不移除，重连后多路音频叠加；`force_sync` 的 `lastJitterDelay/lastEmittedCount` 是模块级全局，多个 pc 时差值错乱；把 `video.playbackRate` 调到 1.1 追延迟，但音频在独立 `<audio>` 元素上，必然音画不同步，且画面会轻微变速。 | 只保留一个 audio 元素并复用；统计状态放进每个 session 对象；追帧改用 `jitterBufferTarget`/丢帧策略，不要改 `playbackRate`；至少在 UI 上显示当前是否在追帧。 |
| FE-21 | `public/static/capabilities/clipboard.js:1-51`；`public/static/connect.js:104-117` | **剪贴板“双向同步”不可靠且无提示**：`getClipboard()` 在脚本加载时自动执行（`clipboard.js:49`），会把设备剪贴板写入浏览器剪贴板，无用户手势、无确认，部分浏览器直接拒绝；`navigator.clipboard` 在 `http://` 下是 `undefined`，`readText().then` 没有 `.catch`，点击“设置剪贴板”产生 unhandled rejection；成功/失败都没有 Toast；大文本会占用 ordered 通道；`console.log("Clipboard from device:", text)` 把剪贴板内容打到控制台。 | 改为用户点击后才读取设备剪贴板；统一用 `try/await/catch` 并 Toast 权限/HTTP 提示；提供“剪贴板同步”开关；限制大小并做分片；移除内容日志。 |
| FE-22 | `public/static/fullscreen.js:6-15, 17-42, 54-71` | **全屏兼容与反馈**：对 `.video-container` 调 `requestFullscreen`，iOS Safari 对非 `<video>` 元素的 Fullscreen API 支持不完整（通常只能走 `video.webkitEnterFullscreen()`），点击全屏可能无任何反应（只有 console 错误）；没有全屏状态按钮图标切换；顶部无条件拦截 `click/dblclick`，虽然能防暂停，但在某些移动浏览器会干扰手势。 | 检测 `document.fullscreenEnabled` 与 iOS，回退到 `video.webkitEnterFullscreen()`；失败时 Toast；用 `fullscreenchange` 同步按钮 active 状态；只在全屏时拦截手势。 |
| FE-23 | `public/static/capabilities/backlight.js:52-95` | **黑屏状态不持久/多标签冲突**：黑屏状态只在当前页面变量 `screenOff` 中，刷新后前端认为“未黑屏”，但设备实际仍黑；只在 `beforeunload` 恢复，浏览器崩溃/断网/进程被杀时 `sendBeacon` 不一定发出，设备会停在黑屏，用户只能重新进入页面点击恢复；两个标签页会互相把对方的黑屏恢复。 | 服务端持久化背光状态并在页面加载时同步（按钮初始态）；提供明确的“恢复屏幕”入口（即使前端状态丢失）；用 `pagehide` + 服务端超时自动恢复兜底；多标签用 BroadcastChannel 协调。 |
| FE-24 | `public/unlock.html:246-250, 302-322, 113`；`webservice/handleUnlock.go:64-80` | **第 5 次输错后锁定倒计时必现 `NaN`**：服务端第 5 次失败会设置 `IsLocked/LockUntil`，但返回体只有 `{"result":"failed","leftTries":0}`，**不带 `lockUntil`**；前端 `new Date(undefined)` 得到 Invalid Date，`diffSeconds=NaN`，`countdown` 显示 `NaN`，`remaining <= 0` 永远为假，遮罩与 `isBlocked=true` 永久停留，用户只能刷新页面（刷新后下一次请求才返回 `lockUntil`，进入正常的 10 分钟倒计时）。另外 `lockUntil` 已过期时会先显示负数；倒计时结束不回查服务端；`alert()` 中断体验。 | 前端校验 `lockUntil`，缺失时回退到服务端 `retryAfter` 秒数字段（需后端补）；`Math.max(0, ...)`；倒计时结束允许重试并回查 `/api/auth/info`；用自绘对话框替换 `alert`。 |
| FE-25 | `public/unlock.html:236`；对照 `webservice/handleUnlock.go:88-89` | **Token 写入 localStorage 但前端从不使用**：后端同时下发 `HttpOnly` Cookie 和 JSON `token`；前端把 token 存进 `localStorage` 后没有任何读取方，等于把本应不可被 JS 读取的凭据复制到 XSS 可达的位置，扩大 FE-02 的危害（2 小时有效）。 | 删除 `localStorage.setItem("token", ...)`；如确需 Bearer，改用内存变量并配合短期 token/刷新机制。 |
| FE-26 | `public/console.html:6, 32`；`public/static/screen.css:37-50`；`public/unlock.html:15, 19` | **移动端适配缺口**：`console.html` 的语言切换在 `<md` 隐藏且无替代入口，手机用户无法切语言；投屏页控制栏固定 60px 宽、十余个 40px 按钮 + 15px 间距在竖屏手机上总高超过视口，只能靠一条 4px 滚动条发现（无提示），UHID 按钮常在首屏外；解锁页 `h-screen overflow-hidden` + 6 行键盘 + 顶部信息，在 iPhone SE 等矮屏会裁切“忘记 PIN”；三个页面都用 `user-scalable=no`。 | 移动端提供语言菜单/设置入口；控制栏改为可折叠底部工具栏或横向滚动并显示更多；解锁页允许滚动/压缩间距；移除 `user-scalable=no`，用 `touch-action` 控制手势；适配 `safe-area-inset-*`。 |
| FE-27 | `public/console.html:6, 41, 204`；`public/screen.html:6, 37`；`public/static/console.css:46` | **可访问性缺口**：全仓库 `grep aria-\|role=` 为 0；图标按钮只有 `title`，没有 `aria-label`（refresh、reconnect、全屏、返回、home、菜单、UHID 全是纯图标）；Toast 容器无 `aria-live`，错误对读屏不可见；`user-scalable=no` 违反 WCAG 1.4.4；焦点样式只有 `.md-input:focus`，按钮/卡片没有 `:focus-visible`；灰色小字（`text-[11px] text-gray-500` on `#1e1f20`）对比度不足；表单 label 用 `data-i18n` 但部分输入无 `id`/`for` 关联。 | 为每个图标按钮补 `aria-label`；Toast 加 `role="status" aria-live="polite"`；恢复缩放；加统一 `:focus-visible` 2px 焦点环；提高对比度到 4.5:1；用 `<ul>/<li>` 表达设备列表；给对话框加 `aria-labelledby`。 |
| FE-28 | `public/static/console.js:862-913` | **自绘 `dmPrompt/dmConfirm` 无对话框语义**：`div` 遮罩没有 `role="dialog"`/`aria-modal`/`aria-labelledby`，没有焦点陷阱（Tab 可跑到背景的删除按钮）、没有关闭按钮、点击遮罩不关闭；`Enter` 直接提交，未检查 `e.isComposing`，中文输入法选词回车会误提交；`innerHTML` 里的 `initial` 造成属性注入（见 FE-02）。 | 改用原生 `<dialog>`（已有 `configModal` 先例）或补全 role/aria/焦点管理；`keydown` 检查 `isComposing`；输入值用 DOM API 赋值。 |
| FE-29 | `public/static/i18n.js:374-380, 382-407`；`public/static/console.js:45, 53`；`public/unlock.html:57`；`console.html:32` | **i18n 缺键/漏翻/硬编码**：`device_ignored/device_unignored` 未定义，`i18n.t()` 返回键名，`\|\| '设备已忽略'` 永远不生效，Toast 显示 `device_ignored`；日文缺 `audio/control`，中文缺 `audio_enable`；`t()` 用 `String.replace` 只替换第一个同名占位符；`setLang` 不更新 `<html lang>` 与 `document.title`，动态卡片/事件需等下次重绘才换语言；投屏页/锁屏页没有语言切换；解锁页“秒后重试”写死在 `unlock.html:57`；backlight 标题、虚拟键盘按键文字、错误提示大量硬编码中文。 | 补键并加 CI 校验（扫描 `i18n.t` 的 key 是否存在）；`replaceAll`；`setLang` 时更新 `lang/title` 并触发重渲染事件；投屏页加语言菜单；所有可见文案走 i18n。 |
| FE-30 | `public/static/console.js:431-490` | **输入校验与错误信息**：IP/端口/配对码无格式或范围校验，`connectDevice` 只检查 `ip` 非空；`pairDevice` 只检查三者非空；失败时 `connectDevice` 一律 Toast“API请求失败”，丢弃服务端 `error`；`pairDevice` 丢弃 `data.error`；配对成功后只把 IP 回填到“连接设备”，不解释配对端口与连接端口不同，用户很容易直接点“连接”用默认 5555 失败；按钮无 loading，连点会并发请求。 | 增加 IP/端口校验与内联错误；显示服务端详情；配对成功引导用户等待 mDNS 设备出现或提示重新输入无线调试端口；按钮 loading + 请求取消。 |
| FE-31 | `public/static/capabilities/uhid_keyboard.js:104-121, 273-505` | **虚拟键盘与中文输入不完整**：组合键（`vkToggleModifier` + `currentModifiers`）与修饰键锁定本身可用，主要缺焦点/中文/关闭/长按重复。虚拟键盘只有在开启 UHID 键盘后才出现（`toggleUHIDKeyboard` 同时做两件事），关闭 UHID 即收键盘，无法“只开软键盘”；没有 `input`/`contenteditable`/`insertText`/composition 路径，中文只能依赖设备端 IME 的候选栏（Web 端无候选、无拼音、无直接文本注入）；没有长按重复（退格/方向键只能一下一下点）；没有关闭按钮，只有侧栏同一个切换键；按键无焦点样式；固定底部覆盖视频约 200–240px，只能拖拽不能缩放；`VK_ROWS` 只有 US QWERTY。 | 把“UHID 开关”和“显示虚拟键盘”拆成两个动作；增加文本输入面板（把文本通过剪贴板/专用文本注入协议发送）；补长按重复、方向键组合、关闭按钮、焦点样式、可缩放/记忆位置；补中文/日文布局与 IME 组合事件。 |
| FE-32 | `public/static/capabilities/uhid_gamepad.js:413-434, 224-322, 500-520` | **UHID 手柄触屏健壮性**：按钮同时注册 `mouse*` 与 `touch*` 两套事件，仅靠 `touchstart` 的 `preventDefault()` 抑制合成鼠标事件（在被动监听/部分浏览器下不可靠），失效时会重复上报；按钮没有 `touchcancel`/`pointercancel`，来电或手势打断可能让按键保持按下；摇杆在 `document` 上监听 `mousemove/mouseup`，页面其他区域滑动也会驱动摇杆；面板没有关闭按钮，不可缩放/调透明度。 | 用 Pointer Events 统一并 `setPointerCapture`；补 `pointercancel/lostpointercapture` 释放；摇杆监听限制在自身元素；面板增加关闭按钮与布局设置。 |
| FE-33 | `public/static/connect.js:4-58, 141-159`；`public/static/console.js:517, 520-523`；`public/static/capabilities/backlight.js:20-24` | **URL 设备 id 被忽略，sessionStorage 旧配置会串设备**：`CONFIG` 只从 `?debug` 或 `sessionStorage['webscreen_device_configs_now']` 读取，从不解析 `/screen/:id`。后果：① 收藏/分享/新标签打开 `/screen/<id>` 时没有 `sessionStorage`，`device_type==='none'` 直接提示“未找到设备配置”；② 浏览器历史前进/后退到另一台设备的 `/screen/<id>`、或手动改 URL 时，页面仍用旧配置连旧设备，而背光按钮用路径里的新 id（`backlight.js:20-24`）去操作另一台设备；③ 配置读完后没有清理，下一次同标签导航会继续复用。 | 让 URL 成为唯一真源：解析 `:id` 并向后端取设备配置（或把配置加密进 URL）；读完后 `removeItem`；启动前校验 URL 设备与配置 `device_id` 一致；背光 serial 改用 `CONFIG.device_id` 而不是路径；新标签打开时给出“从控制台重新发起串流”的明确引导。 |


---

### 3.5 P3

以下 8 项均为 **P3**。

| 编号 | 位置（文件:行） | 描述与影响 | 建议 |
| --- | --- | --- | --- |
| FE-34 | `touch.js:36-60` / `scroll.js:30-54`；`keyboard.js:127-134` / `buttons.js:92-99`；`uhid_*.js`；`console.js:862-913`；`ui.js:6-60` / `console.js:771-786` | **重复实现**：坐标换算 25 行两份；按键包构造两份；UHID create/input/destroy 包在 4 个文件里各写一遍；`dmPrompt`/`dmConfirm` 约 50 行 90% 相同；`showToast` 有两套同名不同签名（`ui.js` 第二参数是 duration，`console.js` 是 type）——一旦同页加载就会互相覆盖/误用。 | 抽出 `js/protocol.js`（包构造）、`js/geometry.js`（坐标）、`js/ui/toast.js`（统一 API）；用 ES module 或至少单一全局命名空间。 |
| FE-35 | `public/static/capabilities/command.js:1-6`；`public/static/video_translate.js`；`console.js:124-134, 960-971, 423`；`screen.html:21-22, 101-103` | **死代码/空文件/坏引用**：`command.js` 是空 IIFE 且未被任何地方加载；`video_translate.js` 220 行未被加载（`screen.html` 里整段注释），且内部 `Tesseract` 全局、`scaleX/scaleY` 未扣黑边、翻译是 `return text` 的 Mock；`parseBitrate` 从未调用；`addWirelessDevice` 从未绑定按钮；`MOCK_DEVICES` 未定义；`toggleBtn.classList.remove('!hidden')` 移除一个从未添加的类；`screen.html` 里还有注释掉的获取剪贴板按钮。 | 删除空文件与未使用函数；OCR 要么完整接入（含覆盖层黑边偏移、worker 生命周期、翻译 API）要么删除；补 lint（no-unused-vars / no-undef）防止 `MOCK_DEVICES` 类问题。 |
| FE-36 | `public/static/i18n.js:1-356`；`public/static/console.css:1-15, 52-122` | **未使用资源**：i18n 定义了 115 个键，静态扫描约 20 个从未被引用（`audio_enable/backend/bitrate/codec_options_placeholder/control/display/frame_rate/leave_empty_disable/max_size/new_display/no_video_codec_options/resolution/unlock_too_many_attempts/use_local_timestamp/use_video_codec_options/video_codec_options/video_encoder` 等）；`cancel` 在同一词典里重复定义（en/zh 各有两次）；中文缺 `audio_enable`；`console.css` 的 `.md-switch::before` 无可见效果，`html { scroll-behavior: smooth }` 与 `body overflow` 无实际滚动，`--md-sys-color-outline-variant` 等变量未使用。 | 清理未用键/变量；用键使用扫描脚本；删除无效果 CSS。 |
| FE-37 | `public/static/connect.js:8-27, 100, 107, 120, 152, 157`；`console.js:85, 88, 382, 516` | **调试入口与日志泄漏**：`?debug` 会返回硬编码的 `127.0.0.1:5555`/`file_path: test/test.h265` 配置，生产环境可绕过控制台设备选择；多处 `console.log` 打印完整配置、设备列表、DataChannel 二进制消息、设备剪贴板内容和 agent 文本。剪贴板内容尤其敏感。 | 用构建期 `DEBUG` 开关或删除；至少把 `console.log` 收敛到 debug 级别；移除剪贴板/设备名等敏感日志。 |
| FE-38 | `connect.js:67-98, 201`；`screen.js:55-76`；`capabilities/uhid_*.js`；`connect.js:316-377` | **卸载/清理缺失**：没有 `pagehide/beforeunload` 去 `pc.close()`/`ws.close()`/`clearInterval`/销毁 UHID 设备；`ResizeObserver` 永不 `disconnect()`；`uhid_*` 只在前端切换时发 destroy，直接关标签页时服务端 UHID 设备要等 PeerConnection 超时/关闭才回收；服务端 `handleScreenWS` 的 `defer conn.Close()` 不会立即关闭 PC。表现为离开页面后 NAS 仍编码/占端口一小段时间。 | 增加统一的 `teardownSession()`，在 `pagehide`/重连/WS 失败时调用；发送 UHID destroy；服务端在 WS 读循环退出时主动关闭对应 subscriber/agent。 |
| FE-39 | `console.css:1-15` vs `console.html:25,65,90`；`screen.css:1-109`；`lock.css:1-61` | **设计代码不统一**：`console.css` 定义了 Material 3 变量，但 HTML 里大量硬编码 `#141414/#1e1f20/#2a2b2c/#333`；圆角混用 `rounded-[24px]`（卡片）、`rounded-[28px]`（对话框）、`rounded-xl`（输入）、`rounded-full`（按钮）；阴影混用 `shadow-md/2xl`；投屏页是另一套 `#121212/#1e1e1e`、8px 圆角、系统字体；锁屏页是 Tailwind 默认 `gray-900/blue-500`、`rounded-2xl`、Heroicons。三个页面像三个产品。 | 建立一套 token（颜色/字号/间距/圆角/阴影/动效）并覆盖三个页面；控件尺寸/圆角统一，删除硬编码色值；图标体系统一（建议全用内联 SVG 或全用打包图标字体）。 |
| FE-40 | `console.html:8, 10-14`；`manifest.json`；`screen.html`（无 manifest 差异） | **PWA/字体资源**：manifest 只有一张 SVG 图标（部分平台安装要求 192/512 PNG/maskable）；没有 Service Worker，`display: standalone` 的离线能力名不副实；Material Symbols/Roboto 从 Google Fonts 拉取，离线时按钮显示 ligature 原文（`devices`/`refresh`），既难看也暴露实现细节。 | 打包 PNG/maskable 图标与字体；按需增加 Service Worker（至少缓存静态资源）；提供字体内 fallback 或图标 SVG 化。 |
| FE-41 | `screen.html:144, 171`；`buttons.js:75`；`console.js:396`；`console.js:520`；`buttons.js:64-70`；`screen.html:7`；`console.js:522-524` | **杂项**：`p = createRotatePacket()` 隐式全局；`window.MANNUAL_ROTATE` 拼写错误且手动旋转后永久锁存；`fetchDevices` 里 `let activeConfigSerial` 遮蔽同名全局，容易误读；`startStream` 拼 URL 未 `encodeURIComponent`（设备 id/串口含 `/`、`#`、`?` 时会截断）；“菜单”按钮发的是 `KEYCODE_APP_SWITCH(187)` 而不是菜单键；`screen.html` 的 `<html>` 无 `lang`、`<title>` 固定 `WebScreen`，不显示设备名/连接状态；`setTimeout(..., 500)` 后再跳转是魔法延迟。 | 逐项小修：显式 `window.`/`const`；重命名标志；用 `URLSearchParams`/`encodeURIComponent`；菜单键改 82 或文案改“最近任务”；投屏页设置 `document.title = deviceName`；删除魔法延迟，改用 `location.assign` 立即跳转。 |

---

## 4. UI/UX 现状评估（对标 Microsoft Fluent Design 2）

### 4.1 信息架构

**控制台**：顶部 App Bar（Logo + 标题 + 语言 + 刷新）→ 标题区（副标题 + 忽略/配对/连接三个按钮）→ 设备卡网格 → （动态插入）设备事件面板。问题：

- 没有左侧导航/工作台骨架，所有能力挤在一个页面；设备事件是全局日志，却被放在网格末尾，设备多时要滚很久才能看到，且与当前选中设备无关；
- 没有设备详情页/抽屉：重命名、断开、重连、配置、开始串流全在卡片和弹窗里，信息密度低；
- 没有搜索、过滤（USB/Wi-Fi/在线/离线）、排序、多选、批量操作；设备多时只能扫卡片；
- “配置设备”把“驱动参数”和“通用参数”放在同一个滚动 modal，没有分区/高级折叠，不区分“本设备”与“全局默认”；保存后没有“已修改/未保存”状态；
- 语言切换只在桌面端 header，移动端完全缺失；忽略设备是隐藏式过滤，入口只有一个无文字图标；
- 没有键盘快捷键/命令面板；没有“最近活动/会话状态”的统一时间线。

**投屏页**：全屏视频 + 右侧 60px 图标栏。没有设备名、连接状态、编码/码率/FPS/延迟、会话时长、音频状态；用户无法判断“黑屏”是设备黑屏、编码失败、网络失败还是 WebRTC 未连上。所有操作都靠 hover `title` 解释，触屏/键盘用户不可发现。

**锁屏页**：上下三段式（品牌/PIN 圆点/数字键盘）。没有剩余尝试次数（只在失败后出现）、没有“显示 PIN”、没有加载/禁用态（提交中键盘仍可点但函数会 return，视觉无变化）、没有“重试/刷新”入口；锁定倒计时遮罩出现时，底层键盘仍可聚焦（可 Tab 到遮罩后的按钮）。

### 4.2 布局、视觉一致性与“工作台感”

| 维度 | 现状 | 问题 |
| --- | --- | --- |
| 栅格/间距 | Tailwind `p-4/6/8`、`gap-3/4/6` 混用 | 没有 4px 基准的设计 token，页面节奏不一致 |
| 圆角 | 卡片 24px、对话框 28px、输入 12px、按钮 999px；投屏页 8px；锁屏 16px/圆形 | 同一产品四种圆角语言 |
| 字体 | 控制台 Roboto，投屏系统字体，锁屏 Tailwind `font-sans`，字号 11/12/13/14/18/20/24 混用 | 无 type ramp；中文 fallback 与数字/英文混排不稳 |
| 颜色 | Material 3 变量 + 硬编码 hex + Tailwind 默认灰/蓝 | 品牌色不统一，深色主题下灰阶对比不稳定 |
| 图标 | Material Symbols（控制台）、内联 SVG（投屏）、Heroicons（锁屏） | 三套图标风格/线宽/尺寸 |
| 阴影/层次 | `shadow-md`、`shadow-2xl`、无阴影；`backdrop-blur` 只用在 header | 没有 elevation 体系，层次靠颜色硬编码 |
| 动效 | `transition-colors`、`scale(0.98)`、`cubic-bezier` 三套；无 `prefers-reduced-motion` | 动效不统一，且对减少动效用户不友好 |
| 密度 | 设备卡大留白（p-5、gap-4），宽屏下三列浪费空间 | 不是桌面管理工作台的“可扫描密度”，更像营销卡片 |

**不符合“现代桌面管理工作台”的具体点**：无三栏/主从布局、无全局搜索、无可排序数据表、无多选批量操作、无设置中心、无连接质量 HUD、无键盘导航、无命令面板、无状态栏、无“会话/活动”时间线、无空状态/骨架屏/错误态区分、无“未保存更改”保护、无撤销。

### 4.3 可访问性（A11y）

- **名称/角色**：全仓库无 `aria-*`/`role`；图标按钮只有 `title`，读屏只能读出 “button”；
- **焦点**：没有 `:focus-visible` 样式（唯一 `:focus` 是 `.md-input`），键盘用户无法看到焦点位置；
- **缩放**：三个页面都 `maximum-scale=1.0, user-scalable=no`，违反 WCAG 1.4.4；
- **对比度**：`text-[11px] text-gray-500` 在 `#1e1f20` 上约 3.5:1，低于 4.5:1；`text-gray-400` 在深色上也偏弱；
- **动态内容**：Toast 无 `aria-live`，连接失败/设备授权提示对读屏不可见；
- **对话框**：原生 `<dialog>` 尚可，但自绘 `dmPrompt/dmConfirm` 无 role/aria-modal/焦点陷阱；`configModal` 标题没有 `aria-labelledby`；
- **触控目标**：控制台图标按钮 `p-2` 约 32×32px，低于 44×44 推荐；投屏页 40px 高按钮在竖向密集排列，误触风险；
- **语义结构**：设备卡是 `div` 网格，没有列表语义；分组标题是插入的 `div`，不是 heading 层级；`<html lang>` 固定 `zh-CN`，切换语言后不变；
- **表单**：部分 label 没有 `for`/`id` 关联（如 “端口” 标签与 `connectPort` 未绑定）；
- **动效/闪烁**：无 `prefers-reduced-motion`；3 秒全量重绘会造成视觉跳动，对前庭敏感用户不友好。

### 4.4 响应式与移动端

- 断点只有 Tailwind 的 `md/lg`（控制台），投屏页与锁屏页没有 `@media`（唯一媒体查询在 `uhid_keyboard.js:357` 的内联样式中）；
- 控制台：`grid-cols-1 md:grid-cols-2 lg:grid-cols-3`，卡片 `p-5`，在 360px 宽度下操作按钮多、每行一个卡片，信息密度低；`pb-20` 预留了移动端底部导航空间但页面没有底部导航；
- 投屏页：60px 右侧栏在手机上可用但按钮太小/太多，需滚动；没有横屏/竖屏布局切换，没有折叠栏；
- 锁屏页：`h-screen overflow-hidden`，矮屏裁切；“忘记密码”在键盘下方，可能不可见；
- 虚拟键盘/手柄是覆盖在视频上的浮层，没有 `safe-area-inset`，iPhone 底部横条会遮挡；手柄面板没有关闭按钮；
- 桌面端同样缺“紧凑模式”，宽屏下卡片留白过多。

### 4.5 与 Fluent Design 2 的差距

| Fluent 2 基准 | 当前实现 | 差距 |
| --- | --- | --- |
| **Design tokens**：颜色/字体/间距/圆角/阴影/动效全部 token 化，支持 light/dark/high-contrast | 只有 `console.css` 的少量 M3 变量；大量硬编码 hex；投屏/锁屏无 token | 无法统一换肤/主题，改一处颜色要全文件搜 |
| **Materials**：Mica/Acrylic，层次靠材质而非纯色 | header 用了 `backdrop-blur`，其余纯色；投屏页纯黑 | 缺少“工作台”的层次感 |
| **Focus**：2px 双色焦点矩形，键盘可达 | 无 `:focus-visible`，无焦点顺序设计 | 键盘用户不可用 |
| **Controls**：32/40px 高度、4/8px 圆角、图标+文字、一致状态（hover/pressed/disabled/loading） | 按钮有 28px 药丸/40px 矩形/圆形键帽；图标按钮无文字；无 disabled/loading 规范 | 控件语言不统一 |
| **Navigation**：NavView/CommandBar/Breadcrumb/Tab | 单层 header，无导航、无面包屑、无命令栏 | 信息架构扁平，扩展性差 |
| **Data**：DataGrid 排序/筛选/多选/列宽/密度 | 卡片网格，无搜索/排序/筛选/多选 | 设备多时不可管理 |
| **Feedback**：InfoBar/TeachingTip/ProgressRing/骨架屏，错误可内联可操作 | 3 秒 Toast；失败只 console；无骨架屏 | 错误不可恢复/不可追溯 |
| **Motion**：150/250ms token、`prefers-reduced-motion` | 手写 0.2s/0.3s/0.4s，无 reduced-motion | 观感不一致 |
| **Accessibility**：WCAG 2.1 AA、44px 目标、名称/角色/状态 | 无 aria、无焦点、禁用缩放、对比度不足 | 不达标 |
| **Density/Theming**：comfortable/compact、light/dark/system、accent | 单一密度、仅暗色、三套色板 | 不可按用户偏好适配 |
| **Localization**：locale 切换、伪本地化、RTL | 部分 i18n，移动端入口缺失，投屏页硬编码中文 | 多语言不完整 |

### 4.6 UI/UX 改造建议（按投入产出排序）

1. **先修“可用性硬伤”**：P0/P1 的连接/坐标/资源问题优先于视觉；否则再漂亮也无法投屏。
2. **建立最小设计系统**：一套 CSS 变量（surface/elevated/accent/error、text 4 级、间距 4/8/12/16/24、圆角 4/8/12、阴影 2 级、动效 150/250ms），三个页面统一使用；把 Tailwind 从 CDN 改为构建期产物。
3. **控制台升级为工作台**：左侧设备分组 + 顶部命令栏（搜索/筛选/刷新/添加）+ 中间可排序设备表/卡片切换 + 右侧设备详情抽屉（状态、配置、事件、会话）；保留卡片作为“舒适模式”，表格作为“紧凑模式”。
4. **投屏页加会话 HUD**：设备名/在线状态/分辨率/FPS/码率/延迟/编码器/音频状态；连接中断时全屏覆盖“正在重连（第 n 次）+ 手动重试 + 返回设备列表”。
5. **统一反馈体系**：内联字段校验 + InfoBar（可关闭、可重试）+ Toast（aria-live）+ loading/disabled 态；所有错误至少给出“发生了什么/下一步做什么”。
6. **移动端专用布局**：投屏页改为底部可折叠工具栏 + 手势；锁屏页允许滚动；控制台语言入口放入设置菜单。
7. **A11y 基线**：aria-label、焦点环、44px 触控、对比度、恢复缩放、`prefers-reduced-motion`、对话框焦点陷阱；作为合并门禁。

---

## 5. 代码重复、死代码与未使用资源

### 5.1 重复代码

| 重复内容 | 位置 | 规模/说明 |
| --- | --- | --- |
| `getScreenCoordinates()` | `touch.js:36-60`、`scroll.js:30-54` | 25 行几乎逐字相同；任何坐标修复都要改两处 |
| `createKeyPacket()` | `keyboard.js:127-134`、`buttons.js:92-99` | 4 字节按键包两份；后续加 metaState 要同步 |
| UHID create/input/destroy 包 | `uhid_mouse.js:301-397`、`uhid_keyboard.js:205-272`、`uhid_gamepad.js:157-224`、`uhid_volume.js:69-105` | 头布局（Type/ID/VID/PID/NameLen/Name/DescLen/Desc）各写一遍，约 120 行重复 |
| `dmPrompt` / `dmConfirm` | `console.js:862-913` | 两个函数 90% 相同（overlay/innerHTML/按钮/键盘） |
| `showToast` | `ui.js:6-60`、`console.js:771-786` | 同名不同签名/不同 DOM，未来同页加载会冲突 |
| schema 拉取与表单 | `console.js:386-409`、`553-593`、`595-708`、`710-767` | 拉取逻辑两套（缓存/不缓存）；渲染与保存各遍历一次 schema，字段类型分支重复 |
| `i18n.t(key) \|\| '中文'` | 约 20 处（`console.js`） | 由于 `t()` 缺键返回 key，fallback 永远不生效，纯噪音 |

### 5.2 死代码/坏引用

| 内容 | 位置 | 说明 |
| --- | --- | --- |
| `command.js` | `public/static/capabilities/command.js:1-6` | 空 IIFE，未被任何脚本引用 |
| `video_translate.js` | `public/static/video_translate.js:1-220` | 未被加载（`screen.html:21-22` 注释）；依赖未加载的 `Tesseract`；坐标未扣黑边；翻译是 Mock |
| `parseBitrate` | `console.js:124-134` | 从未调用，码率输入无解析/校验 |
| `addWirelessDevice` | `console.js:960-971` | 从未绑定按钮（页面只有“无线配对/连接设备”） |
| `MOCK_DEVICES` | `console.js:423` | 未定义，任何 API 失败都会 ReferenceError（FE-05） |
| `toggleBtn.classList.remove('!hidden')` | `console.js:150` | 从未添加过 `!hidden`，无效语句 |
| 注释掉的 UI | `screen.html:21-22, 101-103` | OCR 脚本与“获取剪贴板”按钮整段注释 |
| `#main-app` 解锁成功页 | `unlock.html:118-130`、`lock.css:53-57` | 显示 600ms 后立即跳转，用户几乎看不到，纯多余动效 |
| `window.setDeviceBacklight` / `window.showVirtualKeyboard` | `backlight.js:97`、`uhid_keyboard.js:503-504` | 除定义外没有外部调用方（内部另有直接调用） |

### 5.3 未使用的 i18n/CSS

- 约 20 个 i18n 键从未被引用：`audio_enable, av_sync, backend, bitrate, codec_options_placeholder, control, display, frame_rate, leave_empty_disable, max_size, new_display, no_video_codec_options, resolution, unlock_too_many_attempts, use_local_timestamp, use_video_codec_options, video_codec_options, video_encoder`。
- `cancel` 在 en/zh 中各重复定义一次；ja 缺 `audio/control`；zh 缺 `audio_enable`。
- CSS：`.md-switch::before` 无可见效果（`console.css:82-92`）；`html { scroll-behavior: smooth }`（`console.css:25-27`）与 `body overflow:hidden` 场景冲突；`--md-sys-color-outline-variant` 未被使用；`.lang-btn.active` 在 CSS 中没有定义（只有 Tailwind 类）。
- `manifest.json` 只引用 `logo.svg`，无 PNG/maskable/Service Worker；`logo.svg` 在页面中未被使用。

### 5.4 其他代码质量问题

- `console.js:396` 的 `let activeConfigSerial` 遮蔽全局（`console.js:9`），读者难以判断后续使用哪一个；
- `screen.html:171/175` 的 `p = ...` 未声明（严格模式下会抛错，当前是隐式全局）；
- `MANNUAL_ROTATE` 拼写错误（应为 MANUAL），且 `buttons.js:75` 设为 true 后永不复位；
- `console.js:520-524` 的 500ms 延迟跳转无必要；`startStream` 拼 URL 未编码；
- `connect.js:247-298` 的统计量是模块级全局，`screen.js` 的 `cachedRect` 也是全局，多个会话会互相污染；
- 大量 `console.log` 留在生产代码中，包含配置、剪贴板和二进制消息。

---

## 6. 修复优先级建议

### 立即（本周，P0）

1. **FE-01**：统一 `device_port` 为字符串，补 Wi-Fi 设备端到端测试。
2. **FE-02**：所有 `innerHTML` 拼接改为转义/`textContent`；删除 `localStorage.token`；加 CSP 预研。

### 短期（1 个迭代，P1）

3. **FE-03/FE-04**：引入 `Session` 生命周期对象与幂等 `start()`；实现 WS/ICE 断线检测、指数退避重连、连接状态覆盖层；重连/卸载时释放 PC、WS、audio、interval。
4. **FE-05**：删除/实现 `MOCK_DEVICES`；统一 `fetch` 包装器处理 401 → `/unlock`；错误态 + 重试。
5. **FE-06**：Pointer Events 统一鼠标/触摸，`window` 级 `pointerup`/`blur` 释放。
6. **FE-07**：修复 Wake Lock 初始化与可见性逻辑，失败提示。
7. **FE-08**：解锁页 `finally` 复位 + error/default 分支 + 重试。
8. **FE-09**：自托管 Tailwind 产物与字体/图标。
9. **FE-10**：统一 `updateVideoCache` 触发源（resize/fullscreen/observer），抽坐标纯函数。

### 中期（技术债，P2）

10. 轮询改增量渲染 + `AbortController` + 退避；补搜索/排序/筛选/详情抽屉。
11. 配置弹窗：加载态、校验、分组、bool 类型统一、服务端持久化。
12. 投屏页画质抽屉 + 会话 HUD + 编码器切换；H.265 fallback 结构化同步。
13. 输入能力补齐：右键/中键/长按、组合键 metaState、滚轮单入口、虚拟键盘 IME/文本注入。
14. 剪贴板改为显式授权 + 双向开关 + 错误提示。
15. 移动端布局/语言入口/解锁页滚动/安全区。
16. A11y 基线（aria、焦点、对比度、缩放、44px、reduced-motion）。

### 长期（设计系统，P3）

17. 抽 `protocol.js`、`geometry.js`、`toast.js`、`dialog.js`、`session.js`，统一事件/清理契约。
18. 建立 token 化设计系统，三页统一；控制台从“卡片墙”升级为“导航 + 命令栏 + 数据表/卡片 + 详情抽屉”。
19. 清理死代码/未用 i18n/CSS，接入 ESLint（no-undef/no-unused-vars）、i18n key 校验、CSS 未使用扫描。
20. PWA 自托管（图标/Service Worker/离线兜底）。

---

## 附录 A：审计证据索引

| 主题 | 关键文件:行 |
| --- | --- |
| 页面/资源加载 | `console.html:8-18`、`screen.html:9-22`、`unlock.html:8-11` |
| 控制台状态 | `console.js:6-11, 63-112, 492-494, 818` |
| 设备列表渲染/XSS | `console.js:138-362, 843-858, 999-1014` |
| 配置下发 | `console.js:496-525`、`connect.js:4-58, 149-159` |
| 控制台轮询 | `console.js:1062-1093` |
| WebRTC | `connect.js:60-234`、`screen.js:1-120` |
| capabilities | `connect.js:301-377`、`screen.html:15-20` |
| 坐标 | `screen.js:10-84`、`touch.js:36-60`、`scroll.js:30-54` |
| 鼠标/触摸 | `touch.js:80-225`、`uhid_mouse.js:118-201` |
| 键盘 | `keyboard.js:11-134`、`uhid_keyboard.js:104-505` |
| 滚轮 | `scroll.js:56-105`、`uhid_mouse.js:190-201` |
| UHID 手柄 | `uhid_gamepad.js:224-522` |
| 剪贴板 | `clipboard.js:1-51`、`connect.js:104-117` |
| 背光/常亮 | `backlight.js:1-98`、`keep_screen_on.js:1-39` |
| PIN | `unlock.html:132-332` |
| i18n | `i18n.js:1-415`、`console.html:32-39` |
| 样式/主题 | `console.css:1-245`、`screen.css:1-109`、`lock.css:1-61` |
| 后端协议对照 | `streamAgent/types.go:12-21`、`webservice/handleScreen.go:49-55,129-132,203-216`、`webservice/handleUnlock.go:64-93`、`webservice/android/adbmanager.go:454-464` |

## 附录 B：审计限制

1. 未运行真实设备/浏览器，所有结论来自静态代码与协议对照；FE-01 的 JSON 类型错误依据 Go `encoding/json` 对 `number → string` 的严格行为，建议在真机 Wi-Fi 设备上复现确认。
2. 未覆盖后端安全（认证、ADB、命令执行）与构建/部署链路，仅在必要处引用后端代码解释前端行为。
3. 未检查 `dist/` 构建产物与静态资源 CDN 缓存；报告中行号以当前工作区 `public/` 源文件为准。审计期间 `webservice/`、`streamAgent/` 等后端文件正被并行修改，后端行号可能漂移；`public/` 文件在审计期间未变化（mtime 14:53，审计 14:56-15:07），前端行号稳定。
4. “未实现”指前端没有对应路径/UI；“有缺陷”指存在路径但行为不完整或有明确 bug。
