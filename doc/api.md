# WebScreen HTTP / WebSocket API 契约

> 版本：1.4.0
> 本文是「服务端 ⇄ Web UI ⇄ Android App / fnOS 脚本」之间的唯一接口契约。
> 三种消费方（NAS FPK 的 Web UI、Android APK 的管理界面、CI/运维脚本）都按本文对接。

---

## 0. 通用约定

- 所有 `/api/*` 接口在**启用 PIN 时**需要认证：
  - Cookie `auth_token`（浏览器），或
  - Header `Authorization: Bearer <token>`。
  - 未认证时：请求 `Accept: text/html` 重定向到 `/unlock`，其它返回 `401 {"error":"unauthorized"}`。
- 无认证模式（`-no-auth`）下所有接口直接可用，`/api/status` 会返回风险警示。
- 所有响应均为 JSON，除非特别说明（截图/下载返回二进制）。
- 错误响应统一形如 `{"error":"<message>"}`，HTTP 状态码表达类别。
- 设备标识：`device_id` 为 adb serial（NAS 模式）或 `local`（APK 本机模式）。

---

## 1. 健康检查与状态

### `GET /healthz` — 公开，运维探活

**这是判断「服务是否真的可用」的唯一标准**：fnOS 启动脚本、Android App、CI 都轮询它，而不是检查 PID。

```json
{
  "status": "ok",
  "state": "RUNNING",
  "version": "1.4.0",
  "uptime_seconds": 123.4,
  "time": "2026-11-03T15:00:00+08:00",
  "mode": "nas",
  "home": "/vol1/@apphome/webscreen/home",
  "data_dir": "/vol1/@apphome/webscreen/data"
}
```

- HTTP 200：`RUNNING` / `DEGRADED` / `STARTING` / `RECOVERING`
- HTTP 503：`STOPPED` / `STOPPING` / `ERROR`
- `version` 必须与实际运行二进制一致，用于判断升级是否生效。
- 严格不返回设备名、IP、PIN 等敏感信息。

### `GET /api/status` — UI 状态订阅

服务端**统一维护**的唯一状态源，UI 只展示、不推断。

```json
{
  "state": "RUNNING",
  "state_since": "2026-11-03T15:00:00+08:00",
  "state_message": "service started",
  "version": "1.4.0",
  "mode": "nas",
  "auth_enabled": true,
  "started_at": "...",
  "now": "...",
  "uptime_seconds": 123.4,
  "host": "0.0.0.0",
  "port": "8079",
  "devices":  {"total": 2, "online": 1, "streaming": 1, "usb": 1, "wifi": 1, "local": 0},
  "sessions": {"active": 1, "devices": 1, "max_per_device": 4},
  "pipeline": {
    "agents": 1, "alive": 1, "degraded": 0,
    "video_codec": {"h264": 1}, "audio_codec": {"opus": 1}
  },
  "recovery": {"attempts": 0, "success": 0, "last_at": "..."},
  "components": [
    {"name": "http", "state": "OK", "message": "", "since": "...", "age_ms": 12, "fail_count": 0}
  ],
  "last_error": {"time": "...", "last_time": "...", "component": "video", "message": "...", "count": 3},
  "warnings": ["当前为无认证模式：..."]
}
```

状态机：`STOPPED | STARTING | RUNNING | DEGRADED | RECOVERING | STOPPING | ERROR`。
组件：`http | adb | devices | scrcpy | video | audio | control | webrtc | encoder | storage | root | recovery`，
状态：`UNKNOWN | OK | DEGRADED | FAILED | DISABLED`。

### `GET /api/diagnostics` — 诊断页数据

```json
{
  "status": { /* 同 /api/status */ },
  "build": {"version":"1.4.0","go_version":"go1.27.3","platform":"linux/amd64","commit":"...","build_time":"...","scrcpy_version":"5.0.1"},
  "runtime": {"goroutines":8,"heap_alloc_mb":1,"heap_inuse_mb":2,"num_gc":0,"sys_mb":12,"go_version":"...","platform":"...","num_cpu":4},
  "config": {"mode":"nas","host":"0.0.0.0","port":"8079","data_dir":"...","home":"...","hide_local_desktop":true,
             "udp_port_range":"51200-51299","stun_servers":["stun:..."],"max_clients_per_device":4,"video_stall_threshold_ms":6000},
  "devices": [{ "serial":"...","name":"...","auto_name":"...","status":"ONLINE","raw_state":"device",
                "transport":"USB","address":"","wifi_addr":"","streaming":true,"last_seen":"...",
                "pipeline": { /* DeviceStreamSnapshot */ } }],
  "pipelines": [{
    "device_identifier":"android_XXX_127.0.0.1_0","device_id":"XXX","device_type":"android",
    "subscribers":1,"codec_key":"video/H264+audio/opus","rebuild_count":0,"last_rebuild_at":"...","last_rebuild_reason":"...",
    "state":"OK",
    "agent": {"alive":true,"started_at":"...","video_frames":1234,"video_bytes":4567890,
              "last_video_frame_at":"...","video_age_ms":16,"first_frame_ms":320,
              "audio_frames":600,"last_audio_frame_at":"...","audio_age_ms":20,
              "control_events":42,"idr_requests":3,"write_errors":0,"last_error":"",
              "video_codec":"h264","audio_codec":"opus"}
  }],
  "sessions": [{
    "device_identifier":"...","device_id":"...","receipt":0,"created_at":"...","age_ms":1000,
    "connection_state":"connected","ice_state":"connected",
    "client": {"rtt_ms":12.3,"jitter_ms":1.2,"packet_loss_percent":0.0,"fps":59.8,"bitrate_kbps":4200,
               "video_width":1080,"video_height":2640,"frames_decoded":1000,"frames_dropped":0,
               "freeze_count":0,"audio_bitrate_kbps":96,"updated_at":"..."}
  }],
  "errors": [{"time":"...","last_time":"...","component":"recovery","message":"...","count":1}],
  "transitions": [{"time":"...","from":"STOPPED","to":"STARTING","reason":"service starting"}],
  "adb_events": [{"time":"...","level":"info","message":"..."}]
}
```

### `POST /api/session/stats` — 浏览器上报自身 WebRTC 统计

浏览器每 2 秒把 `RTCPeerConnection.getStats()` 的摘要推回服务端，诊断页展示 RTT/丢包/FPS/码率。

```json
{ "device_identifier": "...", "receipt": 0,
  "stats": {"rtt_ms":12.3,"jitter_ms":1.2,"packet_loss_percent":0,"fps":59.8,"bitrate_kbps":4200,
            "video_width":1080,"video_height":2640,"frames_decoded":1000,"frames_dropped":0,
            "freeze_count":0,"audio_bitrate_kbps":96} }
```
→ `{"ok":true}` / 404 `{"error":"session not found"}`

### `GET|POST /api/device/capture-mode` — Root 特权采集能力检测

`GET /api/device/capture-mode?device_id=<serial>`（缓存 5 分钟）；
`POST` body `{"device_id":"..."}` 强制重新检测。

```json
{
  "device_id": "R5CW7163HAM", "root_available": true, "system_uid_available": true,
  "secure_capture_supported": true, "su_detail": "uid=1000(system) ...",
  "android_sdk": 36, "selinux": "Permissive", "checked_at": "...", "cached": false
}
```

判据是 **`su 1000 -c id` 是否返回 uid=1000**（不是 `adb root`，也不是 uid 0）。
`/api/diagnostics` 的每台设备也会带 `capture_mode` 字段。

### WebSocket 媒体传输（远程兼容模式）

`GET /screen/ws?transport=ws`：同一 WebSocket 上完成会话建立后，服务端发送
`{"status":"ok","transport":"websocket","stage":"webrtc_metainfo",...}`，随后用二进制帧推流：

| 首字节 | 方向 | 含义 |
| --- | --- | --- |
| `0x00` | 服务端→浏览器 | 视频帧：`[0x00] + Annex-B H.264`（首帧含 SPS/PPS，后续可能是不带起始码的单 NAL） |
| `0x01` | 服务端→浏览器 | 控制反馈：`[0x01] + 原始 dataChannel 反馈负载`（剪贴板/文本） |
| `0x02` | 服务端→浏览器 | 音频帧：`[0x02] + Opus 包`（首包为 OpusHead 配置，浏览器用 WebCodecs 解码后按音频缓冲播放） |
| — | 浏览器→服务端 | 与 DataChannel 相同的二进制输入事件包；`0x63` 请求关键帧 |

音频随同一 WebSocket 传输（`0x02` 帧，Opus）；`capabilities.can_audio` 反映会话是否启用了音频。
「无音频」传输模式下不发送音频帧。

### `POST /api/session/keyframe` — 强制关键帧

```json
{"device_identifier":"..."}  →  {"ok":true}
```

---

## 2. 认证

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/auth/info` | 公开。`{"enabled":true,"mode":"pin"}` |
| POST | `/unlock` | 公开。`{"pin":"123456"}` → `{"result":"success","token":"..."}`，失败 `{"result":"failed","leftTries":N}`，锁定 `{"lockUntil":"..."}`。**认证关闭时该接口是 no-op，直接返回 success 且不解析请求体** |
| POST | `/api/auth/logout` | 清除 Cookie |
| POST | `/api/auth/pin` | 设置/修改/关闭认证：`{"enabled":true,"pin":"123456"}` 或 `{"enabled":false}` |

> `enabled:false` 是显式的高风险操作，响应会带 `warning` 字段，UI 必须二次确认。

---

## 3. 设备管理（沿用并扩展）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/device/list` | 设备列表（兼容旧前端） |
| GET | `/api/adb/devices` | 统一设备注册表（USB/WiFi、授权状态、自定义名称、streaming） |
| GET | `/api/adb/events` | 设备事件日志 |
| POST | `/api/adb/usb/rescan` | 重新扫描 USB |
| POST | `/api/adb/device/name` | `{"serial":"...","name":"..."}` 重命名（持久化） |
| POST | `/api/adb/device/wifi` | `{"address":"ip:port"}` 添加无线设备 |
| POST | `/api/adb/device/remove` | `{"serial":"..."}` |
| POST | `/api/adb/device/disconnect` | `{"serial":"..."}` |
| POST | `/api/adb/device/reconnect` | `{"serial":"..."}` |
| GET | `/api/device/configDescription?device_type=android&device_id=...` | 画质/编码器可选值 |
| POST | `/api/screen/backlight` | 受控端黑屏 `{"device_id":"...","off":true}` |

---

## 4. 设备操作（返回/主页/电源/音量/截图…）

统一前缀 `/api/device/ops`，请求体都含 `device_id`。

| 方法 | 路径 | 请求体 | 响应 |
|---|---|---|---|
| POST | `/key` | `{"device_id":"...","key":"back"}` | `{"ok":true}` |
| POST | `/rotate` | `{"device_id":"...","orientation":"natural\|left\|right"}` | `{"ok":true}` |
| POST | `/volume` | `{"device_id":"...","action":"up\|down\|mute\|unmute\|set","level":0-100}` | `{"ok":true,"level":50,"muted":false}` |
| POST | `/screenshot` | `{"device_id":"..."}` | **二进制 PNG**（`Content-Type: image/png`） |
| POST | `/screen-state` | `{"device_id":"...","on":true}` | `{"ok":true,"screen_on":true}` |
| GET | `/info?device_id=...` | — | `{"ok":true,"model":"...","android_version":"...","sdk":34,"resolution":"1080x2640","battery":88,"charging":true,"encoders":["..."]}` |

`key` 允许值（映射到 Android KEYCODE）：
`back | home | recents | power | lock | volume_up | volume_down | mute | camera | menu | enter | delete | wakeup | sleep`
以及 `keycode:<数字>` 形式透传任意 KEYCODE。

---

## 5. 文件管理

前缀 `/api/files`。**所有路径参数都必须经过服务端规范化与越界校验**（拒绝 `..`、绝对路径逃逸、符号链接逃逸）。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/list?device_id=...&path=/sdcard` | `{"path":"/sdcard","entries":[{"name":"DCIM","path":"/sdcard/DCIM","dir":true,"size":0,"mtime":"..."}]}` |
| POST | `/upload` | multipart：`device_id`、`path`（目标目录）、`file`；支持多文件。返回 `{"uploaded":[{"name":"a.txt","size":123}]}` |
| GET | `/download?device_id=...&path=/sdcard/a.txt` | 二进制流，`Content-Disposition: attachment` |
| POST | `/rename` | `{"device_id":"...","from":"/sdcard/a","to":"/sdcard/b"}` |
| POST | `/delete` | `{"device_id":"...","path":"/sdcard/a"}` |
| POST | `/install-apk` | multipart：`device_id`、`file`（.apk）；返回 `{"ok":true,"package":"com.x","output":"..."}` |

权限模型：文件接口与屏幕控制共用登录态，但**必须在服务端校验 `device_id` 属于当前可操作设备**；
禁止把 `path` 直接拼进 shell 命令（必须参数化或用 `adb push/pull`）。

---

## 6. WebSocket 信令（投屏）

### `GET /screen/ws`

1. 浏览器先建立 WS；
2. 浏览器发送一条 JSON（`AgentConfig`）：
```json
{
  "device_type":"android","device_id":"R5CW...","device_ip":"127.0.0.1","device_port":"0",
  "sdp":"v=0\r\n...","av_sync":false,"use_local_timestamp":false,
  "driver_config":{"video_codec":"h264","audio":"true","control":"true","max_size":"0","video_bit_rate":"8000000",
                   "capture_mode":"standard"}   // standard | root | auto（默认 standard）
}
```
> **`device_port` 必须是字符串**（历史坑：控制台传数字会让服务端 `ReadJSON` 直接失败，Wi-Fi 设备无法串流）。

3. 服务端返回：
```json
{"status":"ok","sdp":"v=0\r\n...","stage":"webrtc_init","device_identifier":"android_..._0","receipt":0}
```
4. ICE 连接建立后服务端再发一条：
```json
{"status":"ok","capabilities":{...},"media_meta":{...},"stage":"webrtc_metainfo","device_identifier":"...","receipt":0}
```
5. 之后该 WS 只用于保活（ping/pong）与关键帧请求：浏览器发送**二进制单字节 `0x63`** 触发 PLI。

失败时返回 `{"status":"error","message":"...","stage":"webrtc_init|webrtc_connection|webrtc_start|webrtc_metainfo"}`。

浏览器断线/刷新：服务端在 WS 关闭时立即释放该订阅；最后一个订阅者离开时关闭 scrcpy Agent。
重新连接会得到新的 `receipt`，旧 Track 不会复用。

---

## 7. 控制权治理（单控制者 / 只读 / 交接）

控制权限**在服务端强制**（只藏按钮不是安全边界）。默认 `multi`（历史行为：所有观众可操作），
可切换为 `single`（单控制者，租约 45 秒，15 秒心跳续租）或 `readonly`（只读）。

`device_identifier` 与 `receipt` 来自 `/screen/ws` 的 `webrtc_init` / `webrtc_metainfo` 响应。

| 方法 | 路径 | 请求 | 说明 |
|---|---|---|---|
| GET | `/api/control/state` | query: `device_identifier`, `receipt` | 当前归属状态 |
| POST | `/api/control/mode` | `{"device_identifier":"...","mode":"multi\|single\|readonly"}` | 切换策略 |
| POST | `/api/control/take` | `{"device_identifier":"...","receipt":N,"force":false}` | 取得控制权；`force=true` 抢占 |
| POST | `/api/control/release` | `{"device_identifier":"...","receipt":N}` | 释放控制权 |
| POST | `/api/control/heartbeat` | `{"device_identifier":"...","receipt":N}` | 续租（建议 15s 一次） |

状态响应：
```json
{
  "mode": "single", "has_controller": true, "controller_receipt": 3,
  "since": "...", "expires_at": "...", "lease_ttl_seconds": 45,
  "your_receipt": 3, "is_controller": true, "can_control": true,
  "reason": "", "renew_seconds": 15
}
```

- `single` 模式下：第一个发送输入的会话自动取得控制权；其余会话的输入会被服务端拒绝（`409`）。
- 租约到期（关闭标签页/断网）自动释放，别人可接管，无需等待服务端清理。
- 控制者断开时立即释放租约。
- `/api/diagnostics` 的 `audit_log` 记录登录、PIN 变更、控制权取得/释放等访问日志。

---

## 8. 状态码约定

| 码 | 含义 |
|---|---|
| 200 | 成功 |
| 400 | 参数非法 |
| 401 | 未认证 |
| 403 | 无权限 / 路径被拒绝 |
| 404 | 设备或会话不存在 |
| 409 | 冲突（如设备被占用、并发上限） |
| 500 | 服务端错误 |
| 501 | 功能未实现（过渡期） |
| 503 | 服务不可用（/healthz 专用） |
