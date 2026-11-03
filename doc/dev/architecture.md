> 本文件同时描述 1.4.0 引入的**服务状态机、健康检查与会话生命周期**。

## Big Pictures

```mermaid
graph LR
    subgraph Device
        SCRCPY[Scrcpy Server]
        XVFB[Xvfb]
    end

    subgraph "Go Backend"
        subgraph SDriver ["SDriver (Interface)"]
            DRIVER_IMPL[Scrcpy / Xvfb Driver]
            CH_AV["AVBox Channels<br/>(Video/Audio)"]
            CH_EVENT[Event Channel]
        end

        subgraph Agent ["StreamAgent"]
            STREAMING["Streaming<br/>PTS Calculation"]
            EVENT_PARSER["EventParser<br/>DataChannel Msg → Event"]
        end

        subgraph Service ["WebRTCManager (webservice)"]
            TRACK[pion/TrackLocalStaticSample]
            PC["PeerConnection<br/>(Pion WebRTC)"]
            DC[DataChannel]
        end
    end

    subgraph Browser ["Browser Client"]
        JS_PC[RTCPeerConnection]
        JS_VIDEO["&lt;video&gt; Autoplay"]
        JS_INPUT[Input Listeners]
    end

    %% Media Flow (Video/Audio)
    SCRCPY -->|Raw H.264/Opus| DRIVER_IMPL
    XVFB -->|Raw Pixels/H.264| DRIVER_IMPL
    DRIVER_IMPL -->|"AVBox (Raw)"| CH_AV
    CH_AV --> streamAgent_Process[Process Loop]
    streamAgent_Process -->|media.Sample| STREAMING
    STREAMING -->|WriteSample| TRACK
    TRACK -->|RTP Packets| PC
    PC -->|SRTP| JS_PC
    JS_PC -->|MediaStream| JS_VIDEO

    %% Control Flow (Input)
    JS_INPUT -->|JSON/Binary| JS_PC
    JS_PC -->|DataChannel| DC
    DC -->|OnMessage| EVENT_PARSER
    EVENT_PARSER -->|sdriver.Event| CH_EVENT
    CH_EVENT -->|SendEvent| DRIVER_IMPL
    DRIVER_IMPL -->|Inject| SCRCPY
```

---

## 统一服务状态机（1.4.0）

服务状态**只在服务端维护**（`webservice/health.go`），Web UI / Android App / fnOS 脚本都只订阅它，
不允许「用 PID 是否存在」推断服务好坏。

```
STOPPED ──start──► STARTING ──ok──► RUNNING ◄──────────────┐
   ▲                   │               │  ▲                 │
   │                   │fail           │  │ 组件全部恢复      │
   │                   ▼               ▼  │                 │
   │                 ERROR           DEGRADED               │
   │                                   │  │                 │
   │                                   └──┴──► RECOVERING ──┘
   └──────────────────── STOPPING ◄──── stop
```

- 状态迁移全部经过 `healthRegistry.setState`，带时间戳、原因与最近 30 条迁移历史。
- `RUNNING` / `DEGRADED` / `ERROR` 由组件健康派生；`STARTING` / `RECOVERING` / `STOPPING` / `STOPPED`
  是显式状态，不会被派生逻辑覆盖。
- 组件（可独立观测的子系统）：`http`、`adb`、`devices`、`scrcpy`、`video`、`audio`、`control`、
  `webrtc`、`encoder`、`storage`、`root`、`recovery`，状态为
  `UNKNOWN / OK / DEGRADED / FAILED / DISABLED`。

### 健康检查接口

| 接口 | 用途 | 是否需要认证 |
| --- | --- | --- |
| `GET /healthz` | 探活 + 版本 + 运行时长；200 可用 / 503 不可用 | 否（公开但信息最小化） |
| `GET /api/status` | 状态、设备/会话统计、组件健康、警告 | 启用 PIN 时需要 |
| `GET /api/diagnostics` | 全量：构建信息、运行时、配置、每设备流水线、每会话统计、错误环、审计日志 | 同上 |

### 会话生命周期

```
浏览器 ──WS /screen/ws──► handleScreenWS
   │  1) 发 AgentConfig（含 SDP offer）
   │  2) 服务端 NewSubscriber：建 PC / 共享 Track / 生成唯一 receipt
   │  3) 回 answer，等 ICE connected（25s 超时）
   │  4) Start：ensureAgent（per-device CreateMu，不占全局锁）
   │  5) 回 webrtc_metainfo（含 device_identifier / receipt，用于统计上报与控制权）
   │  6) WS 关闭（刷新/断网）→ 立即 RemoveSubscriber
   └─  最后一人离开 → 关闭 Agent（scrcpy 停止）+ 删除 Broadcaster
```

- `DeviceBroadcaster` 用 `CreateMu` 串行化 Agent 创建，避免「建会话时阻塞所有设备」。
- `Subscriber` 保存 `CreatedAt / 连接状态 / ICE 状态 / 浏览器上报的 getStats`。
- 看门狗 `agentSupervisor` 每 2s 检查每台设备：视频无帧 6s → 请求关键帧 → 仍无帧 → 重建 Agent
  （指数退避 + 熔断冷却），并同步更新组件健康。
- 控制权 `ControlState` 挂在 Broadcaster 上：`multi / single（租约 45s、心跳 15s）/ readonly`，
  输入在服务端 `AllowControl` 处强制校验。

### 前端与后端的边界

- 前端**不推断状态**：只渲染 `/api/status` 与 `/api/diagnostics` 返回的字段。
- 前端每 2 秒把 `RTCPeerConnection.getStats()` 摘要 POST 到 `/api/session/stats`，
  诊断页因此能区分「网络问题 / 设备问题 / 编码器问题 / 控制通道问题」。
- 所有不可信文本（设备名、型号、日志）必须用 `textContent` 渲染，禁止 `innerHTML` 拼接。
