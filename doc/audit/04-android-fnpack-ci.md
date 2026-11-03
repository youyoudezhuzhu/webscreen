# WebScreen 代码审计报告 04：Android APK / fnOS FPK / CI

| 项目 | 内容 |
|---|---|
| 审计对象 | `app/`（Android Root APK，Kotlin）、`fnpack/`（飞牛 OS FPK）、`.github/workflows/`、`docker/`、`docker-compose.yml`、`doc/android-apk.md`、`doc/fnos-fpk.md` |
| 版本基线 | `manifest` / `gradle` 均声明 `1.2.15`，`fnpack/app/.version` 为 `1.1.2`（不一致） |
| 仓库 HEAD | `fd319d3 fix(1.2.15): 修复上一提交中版本文件被清空的问题` |
| 审计基线 | **git HEAD `fd319d3` 的已提交版本**。所有 `文件:行号` 均以该提交为准 |
| 审计方式 | **纯静态只读审计**。未修改任何代码；未执行构建（本机无 Go / Android SDK 工具链，且审计要求只读）。凡涉及运行时行为需真机复验者，正文中标注「需真机复验」 |
| 严重度定义 | **P0** 功能静默失效/不可用且无自愈；**P1** 主要功能受损或存在安全暴露；**P2** 特定条件下失效、可维护性/可观测性缺陷；**P3** 体验、冗余、文档与一致性问题 |

> ⚠️ **重要：审计期间工作区被并行开发改动**
>
> 审计进行中（2026-11-03 14:57–15:05），仓库工作区出现**未提交**的 Go 代码改动与新增文件（`webservice/health.go`、`supervisor.go`、`session.go`、`apiSystem.go`、`apiFiles.go`、`apiDeviceOps.go`、`bootstrap.go`，以及 `main.go`、`webmaster.go`、`jwt.go`、`handleUnlock.go`、`handleScreen.go`、`webRTCManager.go`、`streamAgent/*` 的修改）。这些改动**不是本次审计对象，也未被审计**，其内容仍在变化中（见附录 B）。
>
> 本报告的结论与行号对应的是**提交版本 `fd319d3`**。`app/`、`fnpack/`、`.github/`、`docker/`、`docker-compose.yml` 与两份 doc 在审计期间**未被改动**，因此这些部分的结论不受影响；Go 侧的 PIN/JWT/并发/健康检查类问题可能正被上述改动修复，请以合并后的代码为准复核 §4、§6.1、§8 中相关条目。

---

## 0. 结论摘要

1. **APK 与 FPK 都缺一个"真实生命周期状态机"**：APK 用「进程内 `object` 缓存 + 每 2s 扫 `/proc` + 偶发 `su pgrep`」三套互相矛盾的判据推断状态（`MainActivity.kt:167-200`、`ServerState.kt:63-79`、`WebScreenService.kt:351-357`）；FPK 用「PID 文件 + `kill -0`」判断（`fnpack/cmd/main:34-44`）。两者都不是"服务真实生命周期"，正是任务要求改造的对象。
2. **Android 15/16 上是"绕过"而不是"修复"**：`SDK_INT >= 35` 时干脆不调用 `startForeground`（`WebScreenService.kt:52-61`），manifest 里声明的 `mediaPlayback|specialUse` 成了摆设；由于 `start()` 先试 `startService`、失败才 `startForegroundService`（`WebScreenService.kt:321-344`），从 `BOOT_COMPLETED` 触发时后台服务被拒 → 回落到 FGS → 5 秒内不 `startForeground` → `RemoteServiceException` 崩溃，**开机自启在 Android 15/16 上不可用**。
3. **FPK 升级链路是 P0**：`upgrade_init` 是空的 `exit 0`，`upgrade_callback` 只 `chmod` + 删 PID、不重启（`fnpack/cmd/upgrade_init:1-5`、`upgrade_callback:13-18`）。旧进程继续跑旧 inode，PID 文件却被删掉 → `status` 返回 3（应用中心显示"已停止"）、下次 `start` 端口冲突。表现就是「升级了但功能没变」，且无法通过界面恢复。
4. **`pkill -f "${BIN_DIR}/webscreen"` 匹配不到进程**：`cmd/main:82` 用 `exec ./webscreen` 启动，`argv[0]` 是 `./webscreen`，命令行里不含 `/vol…/@appcenter/webscreen/bin/webscreen`。所谓"兜底清理"（`cmd/main:121`、`uninstall_init:6`）形同虚设，唯一可靠机制是 PID 文件——而升级回调恰好把它删了（问题 3 与 4 叠加）。
5. **两种部署都没有认证兜底**：APK 允许空 PIN 且只在 UI 提示「留空表示不需要 PIN」，FPK **完全不传 `-pin`**（`cmd/main:80,82`），`wizard/install` 也没有 PIN 字段 → NAS 上监听 `0.0.0.0:8079` 的投屏/控制端**对局域网完全开放**，任何能访问 NAS 的人都能操控已连接的手机。
6. **Docker 部署当前 100% 起不来**：`docker-compose.yml:30` 设 `PIN=DISABLED`，`entrypoint.sh:56` 原样传给 `-pin`，`main.go:27-36` 校验长度必须为 6 → `log.Fatal` → 容器秒退 + `restart: unless-stopped` 无限重启。
7. **CI 只"出产物"，不"发版本"**：三个 workflow 分别产 APK、FPK、7 平台二进制 + Docker 镜像，但没有一个创建 GitHub Release（`go.yml:62-65` 已明确注释删除了 release job），而 README 声称 Release 页面有 `.fpk` / `.apk` 两个文件 → 发布靠手工。
8. **文档与实现存在系统性偏差**：`doc/android-apk.md:89-90` 的"前台服务 + 熄屏继续"与代码相反；`doc/fnos-fpk.md:54-55` 的"无需额外反代""改端口自动生效"与「写死 TCP 8079 + `config_callback` 硬编码路径」不符。逐条见 §9。

### 严重度统计

| 级别 | 数量 | 分布 |
|---|---|---|
| P0 | 3 | FPK 升级（1）、FPK 残留进程无法清理（1）、Docker PIN 崩溃（1） |
| P1 | 14 | APK 前台服务/自启（2）、APK 状态判定（1）、RootShell 超时（1）、APK 停止残留（1）、FPK 空 PIN（1）、FPK 日志（1）、FPK config_callback（1）、FPK 启动/陈旧进程（1）、背光恢复（1）、PIN/JWT/并发安全（2）、CI（2） |
| P2 | 18 | 见 §7 |
| P3 | 15 | 见 §7 |

---

## 1. APK 架构审计

### 1.1 组件清单

| 组件 | 文件 | 职责 |
|---|---|---|
| `MainActivity` | `MainActivity.kt` | 单页控制台：Root 状态、启停、地址、PIN、自启开关、日志 |
| `WebScreenService` | `WebScreenService.kt` | 以 `su` 拉起 Go 二进制的宿主服务；通知与前台服务尝试 |
| `RootShell` | `RootShell.kt` | `su -c` 封装、Root 检测、APK 内二进制定位 |
| `ServerState` | `ServerState.kt` | 进程内单例状态 + 500 行环形日志 |
| `BootReceiver` | `BootReceiver.kt` | `BOOT_COMPLETED` / `LOCKED_BOOT_COMPLETED` 自启 |
| `Prefs` | `Prefs.kt` | SharedPreferences：port / pin / autoStart |
| `NetUtils` | `NetUtils.kt` | 选取局域网 IPv4 拼访问地址 |

manifest 只声明 1 个 Activity、1 个 Service、1 个 Receiver，无 Provider、无 WorkManager、无任何第三方依赖（`app/build.gradle.kts` 中无 `dependencies {}`），整体极薄。

### 1.2 启动时序（实际实现）

```
用户点「启动」/ BootReceiver
   └─ MainActivity.onStartClicked()            MainActivity.kt:91
        ├─ PIN 格式校验（6 位数字或空）        MainActivity.kt:99-104
        ├─ prefs.pin = pin                    MainActivity.kt:104
        ├─ ServerState.clearLog()             MainActivity.kt:105
        └─ WebScreenService.start(this)       WebScreenService.kt:321
             ├─ try startService(...)  ← 后台场景必抛 IllegalStateException
             └─ catch → startForegroundService(...)   WebScreenService.kt:334-339
   └─ onStartCommand()                        WebScreenService.kt:33
        ├─ SDK>=35：只写一行日志，不 startForeground   :52-61
        ├─ SDK<35：按 mediaPlayback → specialUse → 无类型 依次尝试 :262-287
        └─ startServer()                      WebScreenService.kt:82
             ├─ 端口占用检查 ss -ltn（仅告警）  :104-110
             ├─ mkdir + cp + chmod + exec     :122-127
             └─ monitor 线程读 stdout + waitFor :139-159
```

### 1.3 前台服务生命周期与 Android 15/16（重点）

**实现不是"提升前台服务"，而是"在新系统上放弃前台服务"**：

```kotlin
// WebScreenService.kt:52-61
if (Build.VERSION.SDK_INT >= 35) {
    ServerState.append("[app] Android 15+：跳过前台服务提升，改用普通服务（规避 ROM 的 FGS 校验）")
} else {
    try { startForegroundCompat() } catch (t: Throwable) { ... }
}
```

manifest 却仍然声明了两种类型：

```xml
<!-- AndroidManifest.xml:34-41 -->
<service
    android:name=".WebScreenService"
    android:exported="false"
    android:foregroundServiceType="mediaPlayback|specialUse">
    <property
        android:name="android.app.PROPERTY_SPECIAL_USE_FGS_SUBTYPE"
        android:value="Streams the device screen over the local network (webscreen server)" />
</service>
```

权限侧声明是完整的（`FOREGROUND_SERVICE` + `FOREGROUND_SERVICE_SPECIAL_USE` + `FOREGROUND_SERVICE_MEDIA_PLAYBACK` + `POST_NOTIFICATIONS`，`AndroidManifest.xml:8-11`），**问题不在"少声明"，而在"声明了却不用"以及类型语义选错**：

- `mediaPlayback` 语义是"继续播放媒体"，本服务实际是"控制/采集设备"，Google Play 审核会判类型不符；正确类型应是 `connectedDevice`（对应 `FOREGROUND_SERVICE_CONNECTED_DEVICE` + `<uses-permission android:name="android.permission.FOREGROUND_SERVICE_CONNECTED_DEVICE"/>`），它同时覆盖 USB/ADB 设备控制语义。
- Android 15 起，`BOOT_COMPLETED` 广播**不允许**拉起 `mediaPlayback` / `dataSync` / `camera` / `phoneCall` / `mediaProjection` / `microphone` 类型的前台服务（对 `targetSdk>=35` 生效）。当前 `targetSdk=34`（`app/build.gradle.kts:39`）暂时豁免；一旦为了 Play 要求升到 35，`BootReceiver` + `mediaPlayback` 第一优先级的组合就会抛 `ForegroundServiceStartNotAllowedException`。
- 代码自身的注释（`WebScreenService.kt:41-51`）承认"startForeground 成功但 ROM 仍在 96ms 后杀进程"，因此结论是"换类型无效 → 不用前台服务"。这解释了"点启动不闪退"，但把问题从"闪退"变成了"无前台保护"。

**由此产生的直接缺陷（P1）**：SDK≥35 上服务不受前台保护、没有 FGS 通知；`start()` 从 `BootReceiver`（后台）调用时第一个分支必然失败，第二个分支要求 5 秒内 `startForeground`，而代码在 35+ 永不调用 → 系统抛 `RemoteServiceException: Context.startForegroundService() did not then call Service.startForeground()`，整个 App 进程崩溃。**结论：Android 15/16 上开机自启不可用**，与文档承诺相反。

### 1.4 如何拉起 Go 二进制

```kotlin
// WebScreenService.kt:112-127
val remote = RootShell.REMOTE_BINARY            // /data/local/tmp/webscreen/webscreen
val args = StringBuilder()
args.append("'").append(remote).append("'")
args.append(" -host 0.0.0.0")
args.append(" -port ").append(port)
args.append(" -local-root")
if (prefs.pin.isNotEmpty()) { args.append(" -pin ").append(prefs.pin) }
val command = listOf(
    "mkdir", "-p", RootShell.WORK_DIR, "&&",
    "cp", "-f", "'${binary.absolutePath}'", "'$remote'", "&&",
    "chmod", "755", "'$remote'", "&&",
    "exec", args.toString()
).joinToString(" ")
```

链条正确：`libwebscreen.so`（`RootShell.kt:82-83`，取自 `applicationInfo.nativeLibraryDir`）→ `cp` 到 `/data/local/tmp/webscreen/webscreen` → `chmod 755` → `exec`。`android:extractNativeLibs="true"` + `packaging.jniLibs.useLegacyPackaging = true`（`app/build.gradle.kts:90-98`）保证了它落成真实文件，这一点设计与文档一致。

缺陷：

- **P2**：`cp -f` 覆盖"正在运行的可执行文件"。Linux 上对运行中的可执行文件写入会 `ETXTBSY`（`cp -f` 有的实现会先 `unlink` 再创建，有的直接失败，toybox 行为随版本而异）。正确做法是 `cp` 到临时名 + `mv` 原子替换，或先停旧实例。
- **P2**：命令以字符串拼接 + `RootShell.run` 内再 `joinToString(" ")` 交给 `su -c`（`RootShell.kt:64`），只靠调用方在 Activity 里校验 PIN 数字（`MainActivity.kt:99-103`、`141-146`，两处重复校验）。`Prefs` 可从任意同一 uid 的代码写入，设计上无第二道防线；路径含空格也会直接拆错命令。
- **P2**：`ss -ltn | grep -q ':$port '`（`:104-107`）依赖设备存在 `ss` 命令。部分 Android 镜像的 toybox **不提供 `ss`**（需真机确认），此时 `output` 为空 → 端口冲突检查静默失效；即使检出也只写日志，不阻断启动。
- **P3**：`-pin` 以明文出现在进程命令行（`/proc/<pid>/cmdline`），同机任意进程可读。应改用环境变量或配置文件。

### 1.5 RootShell：错误处理、超时、注入

```kotlin
// RootShell.kt:61-79
fun run(command: List<String>, timeoutSeconds: Long = 60): Result {
    val su = suBinary()
    return try {
        val process = ProcessBuilder(listOf(su, "-c", command.joinToString(" ")))
            .redirectErrorStream(true)
            .start()
        val finished = process.waitFor(timeoutSeconds, TimeUnit.SECONDS)
        val output = process.inputStream.bufferedReader().readText()
        if (!finished) {
            process.destroyForcibly()
            Log.w(TAG, "su command timed out: ${command.joinToString(" ")}")
            return Result(-1, output, true)
        }
        Result(process.exitValue(), output, false)
    } catch (e: Exception) { ... }
}
```

**P1：超时机制实际无效。** `waitFor(timeout)` 返回 `false` 后，代码先执行 `readText()`（阻塞式读满整个管道直到 EOF），再判断 `!finished` 并 `destroyForcibly()`。也就是说：

- 子进程活着但不再输出（`su` 等待 Magisk/KernelSU 授权弹窗、`su` 守护进程卡死、`pgrep` 被 SELinux 挂起）→ `readText()` 永远不返回，`timeoutSeconds` 完全不起作用，调用线程永久挂住。
- 反过来，子进程输出超过管道缓冲（64KB）时会阻塞在写、`waitFor` 超时，`destroyForcibly` 之前读不到数据——两处都是顺序错误。

正确写法：先用 `process.inputStream` 异步泵，或 `waitFor` 超时后立刻 `destroyForcibly()` 并 `readText()`（已 EOF），且读输出必须在等待之前用独立线程。

**连带影响**：`MainActivity.checkRoot()` 用 `rootCheckInFlight` 防重入（`MainActivity.kt:125-131`），一旦 `RootShell.run` 永久阻塞，该标志永不复位 → 之后再也不会检测 Root，`rootGranted` 保持 `false` → "启动 WebScreen" 按钮永久禁用（`MainActivity.kt:210, 226`），只能杀进程重启 App。

其它问题：

- **P2**：`suBinary()` 按硬编码顺序找绝对路径（`RootShell.kt:26-34`），`/data/adb/ksu/bin/su`、`/data/adb/magisk/su` 之后才回退 `PATH`；APatch 常用 `/data/adb/apd/su`、部分机型在 `/system/bin/su` 但需 `--mount-master`，未覆盖时会拿错。命中与否无日志（只有 `hasRoot` 里打了一次）。
- **P2**：`hasRoot()` 仅凭 `output.contains("uid=0")` 判定（`RootShell.kt:52`）。`su` 的报错文案、或 `id` 输出被包装时可能误判为已授权（例如某些管理器把拒绝原因打印成含 `uid=0` 的提示）。
- **P2**：`run()` 把命令 `joinToString(" ")`（`:64`）——命令参数不做任何转义。当前调用点里 `pkill -f [x]xx`、`ss | grep`、`pgrep` 都是常量，风险可控；但 `WebScreenService` 的 `exec` 超级命令本身就是拼接产物，任何未来把用户输入拼进去的改动都会直接变成 root 命令注入。
- **P3**：`Result.timedOut` 只用于 `ok` 判定，**超时的输出被丢弃**；`fail()` 只记录 `lastError`，不区分"su 被拒/超时/命令失败"，用户看到的永远是同一句 `启动失败: …`。

### 1.6 状态管理（`ServerState`）

```kotlin
// ServerState.kt:10-27
object ServerState {
    const val MAX_LOG_LINES = 500
    @Volatile var running: Boolean = false
        private set
    @Volatile var startTime: Long = 0L
    @Volatile var exitCode: Int? = null
    @Volatile var lastError: String? = null
    ...
}
```

事实：

- `ServerState` 是**进程内单例**，不是持久状态，也不来自服务生命周期回调；Activity 与 Service 同进程时共享，进程被杀即清零。
- `setRunning(value, pid)` 的 `pid` 参数**从未使用**（`ServerState.kt:30`）；`startTime`、`exitCode` **只写不读**（全仓库无消费方，`deviceSummary()` 也无人调用，`ServerState.kt:81`）——即"状态机"的字段都搭好了，但没有被任何 UI/逻辑使用。
- 服务侧 `startServer()` 在**真正启动之前**就 `ServerState.setRunning(true)`（`WebScreenService.kt:130`），失败路径靠 `catch` 回滚（`:162-164`）→ UI 会先闪一下 Running，属于"假成功"窗口。
- 停止路径 `stopServer()` 立即 `setRunning(false)`（`:184`），不校验 Go 进程是否真的消失。

### 1.7 "靠轮询 PID 修正 UI"——任务明确要求改掉的部分

```kotlin
// MainActivity.kt:167-200（每 1 秒触发一次 tick，每 2 秒做一次探针）
val now = System.currentTimeMillis()
if (now - lastStateProbeAt >= 2000) {
    lastStateProbeAt = now
    Thread {
        val pid = ServerState.runningPid()
        val actuallyRunning = pid != 0
        if (actuallyRunning != ServerState.running) {
            ServerState.setRunning(actuallyRunning)
            ServerState.append(if (actuallyRunning) "...已同步" else "...已退出，界面状态已同步")
        }
        handler.post { renderServer() }
    }.start()
}
```

```kotlin
// ServerState.kt:63-79
fun runningPid(): Int {
    var best = 0
    val proc = java.io.File("/proc")
    val entries = proc.list() ?: return 0
    for (entry in entries) {
        val pid = entry.toIntOrNull() ?: continue
        val cmdline = try { java.io.File("/proc/$entry/cmdline").readText() } catch (e: Exception) { continue }
        if (cmdline.contains("webscreen/webscreen")) { if (pid > best) best = pid }
    }
    return best
}
```

**P1：存在三套互相矛盾的"是否在运行"判据。**

| 判据 | 位置 | 数据来源 | 问题 |
|---|---|---|---|
| `ServerState.running` | `ServerState.kt:15` | 进程内缓存，本 App 自己写 | 进程重启即丢；外部启动时不知道 |
| `runningPid()` | `ServerState.kt:63-79` | 直接读 `/proc` | Android 10+（部分机型 9 起）`/proc` 对跨 uid 进程做了 `hidepid` 限制，Go 进程是 **root（uid 0）** 拉起的，普通 App 读 `/proc/<root-pid>/cmdline` 大概率被拒/不可见 → 恒返回 0 |
| `detectRunning()` | `WebScreenService.kt:351-357` | `su -c pgrep -f '[w]ebscreen/webscreen'` | 能拿到真实结果，但每次都要 `su`，只在 `onResume` 调用一次 |

如果 `runningPid()` 在真机上确实恒为 0（需真机复验，属高置信度推断），那么 `tick` 会在服务明明在运行时把 `running` 翻成 `false`，界面显示 `● Stopped`、日志打印"进程已退出，界面状态已同步"，用户于是再点"启动" → 第二个实例抢 8097/8079 → 失败。**这正是任务要求"改为真实生命周期状态机"的原因，而当前实现只是把轮询做得更勤，不是修复。**

同时 `runningPid()` 还有两个副作用：

- 起始瞬间，`su -c "mkdir … cp … webscreen …"` 的**包装 shell 命令行本身**包含 `/data/local/tmp/webscreen/webscreen`，会被当成 webscreen 进程命中（`cmdline.contains("webscreen/webscreen")`）→ 短暂假阳性。
- 每 2 秒遍历 `/proc` 全部条目并对每个 pid 读一次文件，功耗/IO 都很浪费。

### 1.8 开机自启

```kotlin
// BootReceiver.kt:11-26
override fun onReceive(context: Context, intent: Intent?) {
    val action = intent?.action ?: return
    if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_LOCKED_BOOT_COMPLETED) return
    val prefs = Prefs(context)
    if (!prefs.autoStart) { Log.i(TAG, "auto start disabled, nothing to do"); return }
    try { WebScreenService.start(context) } catch (e: Exception) { ... }
}
```

- **P1**：见 §1.3——`start()` 在后台先 `startService` 必失败（Android 8+ 后台启动限制），回落到 `startForegroundService` 后，SDK≥35 分支不调用 `startForeground` → `RemoteServiceException` 崩溃。**Android 15/16 上"开机自动启动"实际不可用。**
- **P2**：`LOCKED_BOOT_COMPLETED` 只有在组件声明 `android:directBootAware="true"` 时才会投递（`AndroidManifest.xml:43-51` 未声明）；即使投递，`Prefs` 读的是凭据加密存储，解锁前访问会抛 `IllegalStateException`。
- **P2**：`BootReceiver` 没有 `goAsync()` / 超时保护，`WebScreenService.start()` 只是发 Intent 所以还好；但没有任何"启动结果回执"，自启失败对用户完全不可见（只有 logcat）。
- **P3**：自启只在 `onReceive` 判断 `prefs.autoStart`，`autoStart` 在 UI 上改完立即写盘（`MainActivity.kt:62-64`）✓。

### 1.9 通知

```kotlin
// WebScreenService.kt:227-245
val builder = Notification.Builder(this, CHANNEL_ID)
    .setContentTitle(getString(R.string.app_name))
    .setContentText(getString(R.string.notification_running, address))
    .setSmallIcon(R.drawable.ic_stat_webscreen)
    .setContentIntent(openIntent)
    .setOngoing(true)
    .addAction(Notification.Action.Builder(null, getString(R.string.action_stop), stopIntent).build())
```

- 通道 `IMPORTANCE_LOW`、`setOngoing(true)`、带"停止"动作、点按回到 Activity——设计合理。
- **P2**：`updateNotification()` 只在启动成功后调用一次（`WebScreenService.kt:161, 296-303`）。进程意外退出时既不取消也不改成"已停止"（`onDestroy` 只写日志，`:73-78`）→ 通知长期显示"运行中 · http://…"，误导用户；`address` 也只在构建时取一次，Wi-Fi 换网后不刷新。
- **P2**：SDK≥35 无 `startForeground`，只剩 `manager.notify()` 的普通常驻通知；用户若拒绝 `POST_NOTIFICATIONS`（`MainActivity.kt:247-255` 请求但无拒绝处理），就完全没有任何界面外提示。
- **P3**：通知里没有端口、没有 PID、没有"最近错误"；也不提供"重启"动作。

### 1.10 日志收集

```kotlin
// WebScreenService.kt:139-157
monitor = Thread {
    try {
        started.inputStream.bufferedReader().forEachLine { line -> ServerState.append(line) }
    } catch (e: Exception) { ServerState.append("[app] log reader stopped: ${e.message}") }
    val code = try { started.waitFor() } catch (e: InterruptedException) { -1 }
    process = null
    if (ServerState.running) { ServerState.setExited(code); ServerState.append("[app] webscreen exited with code $code") }
}
```

- 通过 `su` 子进程的 `stdout`（`redirectErrorStream(true)` 合并 stderr）逐行收进内存环形队列，最多 500 行（`ServerState.kt:12, 47-56`），同时 `Log.i("WebScreen", line)` 写 logcat（`:49`）——这是当前唯一可用的排障通道。
- **P2：日志不落盘。** App 进程被杀/重启后历史全丢；没有导出（分享/另存文件）入口；`clearLog` 会直接清空（`MainActivity.kt:69-72`）。对一个"要在客户手机上排障"的工具，这基本等于没有日志能力。
- **P2：日志无时间戳、无级别、无来源标记**，`ServerState.append` 只是原样入队；`renderLog` 每秒比较 `lines.size`（`MainActivity.kt:237-243`），内容变化但行数不变（例如同一行被替换）时不会刷新。
- **P3**：`forEachLine` 在 UI 线程之外 ✓，但 `ServerState.append` 内部 `Log.i` 对每行都写 logcat，scrcpy 高频输出时会刷爆 logcat 环形缓冲、把关键错误挤掉。

### 1.11 构建配置（APK）

| 项 | 现状 | 评价 |
|---|---|---|
| `compileSdk` / `targetSdk` | 34 / 34（`app/build.gradle.kts:34, 39`） | **P3**：Google Play 自 2025-08 起要求新应用 `targetSdk>=35`；本项目靠侧载规避，但 35+ 行为差异已在 §1.3 暴露 |
| `minSdk` | 26（Android 8.0） | 与文档"Android 8+"一致 |
| `versionCode` | `git rev-list --count HEAD`（`:10-22`） | **P3**：浅克隆/无 git 环境回落 1，会导致"无法覆盖安装"；CI 用 `fetch-depth: 0` 规避 ✓ |
| `versionName` | 硬编码 `1.2.15`（`:41`） | **P3**：与 `manifest`、`fnpack/app/.version`、git tag 四处人工同步，已出现 `.version=1.1.2` 漂移 |
| 签名 | 可用环境变量注入固定 p12，否则用 debug 签名（`:27-30, 44-55, 57-68`） | 设计合理；但**测试私钥入库**（见 §5） |
| ABI | 仅 `arm64-v8a`（`:79-85`） | 与文档一致；32 位设备直接装不上 |
| 依赖 | 无 `dependencies {}` | 极简，无第三方供应链风险 |

---

## 2. FPK 架构审计

### 2.1 manifest 字段核对

```ini
# fnpack/manifest:1-12
appname               = webscreen
version               = 1.2.15
display_name          = WebScreen
desc                  = WebScreen 是运行在飞牛 NAS 上的 Android 投屏与控制服务：…
platform              = x86
source                = thirdparty
maintainer            = youyoudezhuzhu
distributor           = youyoudezhuzhu
distributor_url       = https://github.com/youyoudezhuzhu/webscreen
desktop_uidir         = ui
desktop_applaunchname = webscreen.Application
micro_app             = true
```

| 字段 | 结论 |
|---|---|
| `appname` / `version` / `display_name` / `desc` / `source` / `platform` / `maintainer` / `distributor` | ✅ 均使用官方字段名（未出现 `arch`/`description`/`developer`/`icon` 等禁用字段），`version=1.2.15` 符合 `x.y.z` 规范 |
| `desktop_uidir = ui` + `desktop_applaunchname = webscreen.Application` + `app/ui/config` key `webscreen.Application` | ✅ 三处对齐（`app/ui/config:3`） |
| **缺 `service_port`** | ❌ **P2**：fnOS 不注入 `TRIM_SERVICE_PORT`，应用中心不知道服务端口，也无法做端口占用预检；`ui/config` 只能写死 `8079` |
| **缺 `checkport`** | ❌ **P2**：默认值即使为 `true` 也缺少 `service_port` 配合，启动前端口检查落空 |
| **缺 `ctl_stop`** | ⚠️ **P3**：启停按钮显示依赖默认值，行为不确定 |
| **缺 `os_min_version`** | ❌ **P3**：老版本 fnOS 也能装，失败在运行时才暴露 |
| `platform = x86` | ✅ 与包内 `linux/amd64` 二进制一致，能阻止 ARM NAS 安装（文档 §8 也这么写） |

### 2.2 9 个生命周期脚本逐条

| 脚本 | 实现 | 结论 |
|---|---|---|
| `install_init` | `exit 0` | ✅ 合理（无依赖需预检） |
| `install_callback` | 建 `TRIM_PKGVAR`/`TRIM_PKGHOME`、`chmod +x` 两个二进制、清 socket/pid/标记、探测 `/dev/bus/usb` 写 `info.log` | ✅ 基本正确；**P3** `rm -f "${TRIM_APPDEST}/web.sock"` 是僵尸逻辑（从未创建 socket） |
| `upgrade_init` | **只有 `exit 0`** | ❌ **P0**：违反"升级前必须停服务"的硬规则，旧进程继续占端口/旧 inode |
| `upgrade_callback` | `chmod +x` ×2 + `rm -f web.sock app.pid` | ❌ **P0**：不重新拉起服务；还删掉 PID 文件，使 `status` 永久返回 3 |
| `uninstall_init` | `pkill -f "${TRIM_APPDEST}/bin/webscreen"`、`pkill scrcpy`、删 socket/pid/标记 | ❌ **P1**：webscreen 的 `pkill` 匹配不到（见 §2.4）；**P2** 删了 `adb-started-by-app` 却不执行 `adb kill-server` → 遗留 root adb server 占 5037 |
| `uninstall_callback` | `wizard_data_action=delete` 时 `rm -rf $TRIM_PKGVAR` | ✅ 与 `wizard/uninstall` 对应；**P3** 未清理 `TRIM_PKGHOME`（当前也无数据放那里） |
| `config_init` | `exit 0` | ✅ |
| `config_callback` | 调 `${TRIM_APPDEST}/cmd/main stop\|start`，全部 `>/dev/null 2>&1 \|\| true` | ❌ **P1**：路径很可能不存在，且错误被完全吞掉（见 §2.5） |
| `main` | `start` / `stop` / `status` | ⚠️ 见下，多处缺陷 |

`cmd/*` 的文件权限全部为 `100755`（`git ls-files -s` 可证），`scripts/build-fpk.sh:50` 打包前再 `chmod +x fnpack/cmd/*` ✅。

### 2.3 `cmd/main` 详解

```bash
# fnpack/cmd/main:5-20
LOG_FILE="${TRIM_PKGVAR}/info.log"
APP_LOG="${TRIM_PKGVAR}/webscreen.log"
PID_FILE="${TRIM_PKGVAR}/app.pid"
ADB_FLAG="${TRIM_PKGVAR}/adb-started-by-app"
BIN_DIR="${TRIM_APPDEST}/bin"
PORT="${webscreen_port:-8079}"
export webscreen_datadir="${TRIM_PKGVAR}"
export webscreen_hide_local_desktop="${webscreen_hide_local_desktop:-1}"
RUN_USER="${wizard_webscreen_run_user:-root}"
[ "${RUN_USER}" = "package" ] && RUN_USER="webscreen"
```

**正确的地方**：路径全部走 `TRIM_*`（无硬编码 `/var/apps/<app>`）；`webscreen_datadir` 指向 `TRIM_PKGVAR`，与 `webservice/android/adbmanager.go:137-148` 的 `dataDir()` 对齐，设备注册表升级不丢；`webscreen_hide_local_desktop=1` 与 `webservice/apiDevices.go:29-45` 的隐藏逻辑对齐；`status` 严格返回 0/3（`:144-150`）✅。

**缺陷**：

1. **P0** `start_process()` 用 `bash -c "cd ${BIN_DIR} && exec ./webscreen …"`（`:82`），而 `stop_process()` 的兜底是 `pkill -f "${BIN_DIR}/webscreen"`（`:121`）。`exec ./webscreen` 之后 `/proc/<pid>/cmdline` 是 `./webscreen` + `-host 0.0.0.0` + `-port 8079`（NUL 分隔），**不含绝对路径**，`pkill -f` 不会命中。因此：
   - `stop` 唯一有效的路径是 PID 文件（`:102-118`）；
   - 一旦 PID 文件丢失（`upgrade_callback:16` 就删、安装脚本 `install_callback:22` 也删、人工误删），残留进程再也无法通过脚本停止，端口一直被占；
   - `uninstall_init:6` 同理，卸载后 webscreen 仍占 8079。
2. **P1** 启动成功判据是 `sleep 2` + `kill -0`（`:87-93`），不是健康检查。`webscreen` 的 `Serve()` 里 `gin.Run` 失败会 `log.Fatalf`（`webservice/webmaster.go:144-147`），进程确实会退出，所以 2 秒通常够；但"进程活着 ≠ HTTP 可用"（例如 adb 卡住、`app_process` 起不来），且 `sleep 2` 是硬等待、不可配置。
3. **P1** 启动前**不清理陈旧进程、不检查端口**。`status` 只看 PID 文件（`:34-44`），PID 被复用/僵尸时误报"运行中"；`start_process` 发现 `status` 为真就直接返回 0（`:63-66`），即使那个 PID 其实是别的程序。
4. **P1** `: > "${APP_LOG}"`（`:70`）每次启动清空 `webscreen.log`——**崩溃证据被下一次启动抹掉**。`info.log` / `webscreen.log` 均无大小上限、无轮转（全仓库 `grep trim_log|logrotate` 无结果），长期运行会把 `@appdata` 分区写满。
5. **P1** 运行用户逻辑：`RUN_USER=package` 时执行 `su -s /bin/bash webscreen -c …`（`:79-80`），但 `config/privilege` 固定 `run-as: root` 且**未声明 `username`**（`config/privilege:1-5`），`webscreen` 用户是否存在取决于 fnOS 是否按 appname 建用户；`id "${RUN_USER}"` 失败即静默走 root 分支（`:82`），用户以为降权、实际仍 root，且日志里没有任何提示 → **向导选项不可靠**。
6. **P2** `PORT="${webscreen_port:-8079}"` 未做数字/范围校验，直接拼进 `bash -c "… -port ${PORT}"`（`:80,82`）。应用设置里的环境变量若被写成 `8079; rm -rf /tmp/x`，就是**以 root 执行的命令注入**；写成 `abc` 则 `webscreen` flag 解析失败退出。
7. **P2** `start_adb`（`:49-60`）先写标记再启动，`adb start-server` 失败也留下标记；用 `ss -ltn | grep ':5037 '` 探测，`ss` 不存在时永远走"本应用启动"分支。
8. **P2** 未按 fnOS 规范 `export DATA_LIBRARY_PATH="${DATA_LIBRARY_PATH:-${TRIM_PKGVAR}}"`、未无条件 `export HOME="${TRIM_PKGHOME}"`。当前 Go 代码只读 `webscreen_datadir`，所以不炸；但 `adb start-server` 的 `$HOME/.android`（adbkey）落在 fnOS 注入的 `HOME=/root`，切到 package 用户后 adb 密钥会写不进去，属于"埋着的坑"。
9. **P3** `rm -f "${TRIM_APPDEST}/web.sock"`（`:132`）：本应用从不创建 Unix socket，也不接统一网关，这行是从模板抄来的死代码，反而掩盖了"网关未启用"的事实（见 §2.6）。
10. **P3** `log_msg`/`log_err` 直接 `>> "${TRIM_PKGVAR}/info.log"`（`:23,27`），`TRIM_PKGVAR` 为空时会写 `/info.log`（root 可写，静默成功）；多个脚本重复定义同一函数（`install_callback:7-9`、`upgrade_callback:7-9`、`config_callback:6-7`）。

### 2.4 端口 / 数据目录 / 日志汇总

| 项 | 实现 | 结论 |
|---|---|---|
| 端口来源 | `webscreen_port`（默认 8079，`cmd/main:10`），仅 `webscreen` 一处使用 | ⚠️ `app/ui/config:8` 写死 `"port": "8079"` → 改端口后桌面入口仍开 8079，控制台打不开（P2） |
| 监听地址 | `-host 0.0.0.0`（`cmd/main:80,82`） | ⚠️ 无法限制到 127.0.0.1，配合"无 PIN"= 完全暴露（P1） |
| 数据目录 | `$TRIM_PKGVAR`：`devices.json`（`adbmanager.go:126`）、`info.log`、`webscreen.log`、`app.pid`、`adb-started-by-app` | ✅ 与文档 §6 一致 |
| 升级保留 | 数据全在 `TRIM_PKGVAR`，不改 | ✅ 与文档 §2 一致 |
| 日志上限/轮转 | **无** | ❌ P1（见 §2.3-4） |
| PID 清理 | `stop` 删、`install_callback` 删、`upgrade_callback` 删 | ⚠️ 删得太积极：升级时删 PID 却不停进程（P0 组合） |

### 2.5 `config_callback` 的硬编码路径

```bash
# fnpack/cmd/config_callback:9-10
"${TRIM_APPDEST}/cmd/main" stop >/dev/null 2>&1 || true
"${TRIM_APPDEST}/cmd/main" start >/dev/null 2>&1 || true
```

fnOS 的布局是 `/var/apps/<app>/cmd/main`（`cmd/` 在包根），`TRIM_APPDEST` 指向 `/vol{n}/@appcenter/<app>`（代码目录）。参考实现里为了兼容，是用循环依次探测 `$FILEDIR/main`、`$APPDEST/../cmd/main`、`$APPDEST/cmd/main`、`/var/apps/<app>/cmd/main` 四个候选。这里只写死一个、还 `|| true` + 重定向到 `/dev/null`、最后无条件 `exit 0` → **改端口"保存成功"但服务没重启，也没有任何错误线索**（P1）。正确做法：探测候选路径，失败写 `$TRIM_TEMP_LOGFILE` 并 `exit 1`。

### 2.6 网关配置

`app/ui/config`：

```json
{
    ".url": {
        "webscreen.Application": {
            "title": "WebScreen 控制台",
            "icon": "images/icon_{0}.png",
            "type": "iframe",
            "protocol": "http",
            "port": "8079",
            "url": "/",
            "allUsers": false
        }
    }
}
```

- 走的是"写死 TCP 端口"的备选方案，**没有** `gatewayPrefix` / `gatewaySocket`。按 fnOS 的规则，面板若经 HTTPS/FnConnect 远程访问，iframe 里的 `http://NAS:8079` 会被浏览器按混合内容拦截 → **`doc/fnos-fpk.md:54` 的"已验证可经飞牛远程访问，无需额外反代"与实现不符**（P2）。
- `cmd/main:132` 的 `rm -f ${TRIM_APPDEST}/web.sock` 说明作者曾考虑统一网关，但代码里既没有监听 socket 的入口，也没有注册 `gatewaySocket`——死逻辑。
- `"allUsers": false` 配合 `micro_app = true`：只有管理员能看到入口，与"无 PIN、局域网任意人可访问 8079"形成反差（入口受限但端口敞开）。

### 2.7 `scripts/build-fpk.sh`

```bash
# scripts/build-fpk.sh:52-57
cd fnpack
./fnpack-1.2.3-linux-amd64 build
cd "${ROOT}"
ls -la fnpack/*.fpk 2>/dev/null || { echo "未生成 .fpk，请检查 fnpack 输出"; exit 1; }
echo "构建完成：版本 ${VERSION}"
```

- **P3**：在**仓库目录内**直接 `fnpack build`，违反"必须在独立暂存目录打包"的纪律（fnpack 会给被处理目录封 `0000` ACL，`cp -r` 会传染；本地开发机可能因此产生删不掉的目录）。
- **P3**：不解析 `Packing successfully`。fnpack 打包失败时**退出码仍为 0**（真机实测），`ls fnpack/*.fpk` 只要残留一个旧包就会判"成功"，把旧包当新包发布。应 `grep -q "Packing successfully"` + 先 `rm -f fnpack/*.fpk`。
- **P3**：`VERSION="$(cat fnpack/app/.version)"`（`:8`）= `1.1.2`，而 `manifest` 是 `1.2.15`；脚本不写 manifest，只把 1.1.2 打到最后一行日志里误导排障。`.version` 文件还会被 fnpack 打进 `app.tgz`（无用途垃圾）。
- ✅ 优点：强制走 `make ci`（先构建 `sdriver/linux/bin/recorder`，解决 `//go:embed bin/recorder` 在干净检出里找不到文件的问题，`:14-17`）；adb 用 `platform-tools-latest-linux.zip` 下载并保留 `NOTICE.txt`；`set -euo pipefail`；不用 `adb version | head`（避免 SIGPIPE）。
- **P2**：adb 下载没有校验和/签名，且 `if [ ! -x "${BIN_DIR}/adb" ]` 会复用上一次的旧 adb（版本漂移不可见）。
- **P2**：`chmod +x fnpack/cmd/*` 只保证源码树里的权限；**打包在源码树里进行**，若 CI 缓存在仓库内产生 `fnpack/webscreen.fpk`，会被下一次 `fnpack build` 当作输入一起打包（体积膨胀/信息泄漏）。

---

## 3. CI 流程审计

### 3.1 `build.yml` —— APK

| 步骤 | 内容 | 评价 |
|---|---|---|
| 触发 | `push` main/master、`pull_request`、`workflow_dispatch`（`:3-8`） | ⚠️ 未加 `paths` 过滤，改文档也跑 8 分钟全流程（P3） |
| 权限 | `contents: read`（`:10-11`） | ✅ 最小权限 |
| Go | `setup-go@v5` + `go-version: 'stable'`（`:23-26`） | ⚠️ P2 浮动版本，与 `go.mod:3` 的 `go 1.27.0` 不绑定 |
| 构建 | `make ci DIST_DIR=dist SUFFIX="-android-arm64"`（`:37`） | ✅ Makefile 对 android 追加 `-checklinkname=0`（Go 1.23+ 必需） |
| 装包 | `cp dist/... app/src/main/jniLibs/arm64-v8a/libwebscreen.so` + `chmod 755`（`:41-46`） | ✅ |
| JDK | temurin 17（`:48-52`） | ✅ 与 `jvmTarget=17` 匹配 |
| SDK | 手工 `sdkmanager "platforms;android-34" "build-tools;34.0.0"`，整行 `\|\| true`（`:57-62`） | ❌ P2：`command -v sdkmanager` 失败时变量为空，命令直接"not found"却被 `\|\| true` 吞掉，错误推迟到 Gradle 阶段 |
| 签名 | `base64 -d ci/signing/webscreen.p12.b64` + `keytool -list` 验证（`:66-69`） | ✅ 实测该 p12 可解码、口令 `webscreen` 正确、证书有效期至 2054 |
| 出包 | `./gradlew assembleDebug`（`:79`） | ✅ 实测 wrapper 为 Gradle 8.7、AGP 8.5.2，兼容 |
| 产物 | artifact `WebScreen-debug`（`:84-89`） | ⚠️ 只有 debug 包；无 Release、无签名区分、无版本号文件 |

**能否构建成功**：静态判断**可以**（工具链版本互相匹配、keystore 有效、`fetch-depth: 0` 保证 `versionCode` 可用）。风险点见上表（P2）与「无测试」（§3.4）。

**可以改进**：

1. 加 `paths` 过滤（`app/**`、`*.go`、`go.mod`、`Makefile`、`gradle/**`、`build.gradle.kts`、`settings.gradle.kts`）。
2. 用 `go-version-file: go.mod` 替代 `'stable'`；或显式 `1.27.x`。
3. `sdkmanager` 步骤加 `set -e` 与显式路径回退，不要 `|| true`。
4. 出包后校验 `unzip -l | grep lib/arm64-v8a/libwebscreen.so`（去掉 `|| true`）与 APK 签名证书指纹，避免发出"能装但跑不起来"的包。
5. 把 `versionName` 与 `manifest.version` 做一致性断言（当前四处版本已漂移）。

### 3.2 `build-fpk.yml` —— FPK

| 项 | 内容 | 评价 |
|---|---|---|
| 触发 | `push` main + `paths`（`fnpack/**`、`scripts/build-fpk.sh`、`**.go`、`go.mod/sum`、`public/**`、workflow 自身）+ PR + dispatch（`:4-17`） | ⚠️ P2：`Makefile`、`sdriver/linux/bin` 生成逻辑、`scripts/make-fpk-icons.py` 之外的非 go 资源改动不会触发 |
| 步骤 | `bash scripts/build-fpk.sh`（`:31-32`） | ✅ 与本地构建一致；`checkout` 未设 `fetch-depth: 0`，但脚本不需要 git |
| 产物 | artifact `WebScreen-fpk`（`fnpack/*.fpk`） | ⚠️ P2：无 `push.tags` 触发 → **打 tag 不会出 fpk**；无 Release 上传 |
| 其它 | 无 Go 缓存、无 `permissions`、无 `concurrency` | P3 |

**能否构建成功**：静态判断**可以**（fnpack 二进制已入库且有执行位、`cmd/*` 有执行位、platform-tools 可下载、`make ci` 会先产 recorder）。风险：Google CDN 偶发不可达；`.version` 与 manifest 版本不一致只影响日志。

### 3.3 `go.yml` —— 7 平台二进制 + Docker 镜像

- 矩阵 `linux/windows/darwin × amd64/arm64` + `include: android/arm64`（`:19-25`），每平台跑 `make ci`（`:52`），上传 `dist/`（`:55-60`）。
- 问题：
  1. **P1** 没有 release job（`:62-65` 注释明确说明已移除）→ tag 推送后 Release 页面不会自动出现 `.fpk`/`.apk`，与 README「Release 只保留两个文件」的交付方式脱节，靠人工上传。
  2. **P2** docker job 只在 tag 上跑（`:67-71`），但 metadata 里 `latest` 只在 `refs/heads/main` 生效（`:104,126`）→ **`latest` 永远不会被推送**；`type=semver` 要求 tag 形如 `v1.2.15`。
  3. **P3** docker 镜像名来自 `secrets.DOCKERHUB_USERNAME`，而 `docker-compose.yml:7` 写死 `dukihiroi/webscreen-full:latest` → 换账号即拉不到；两个镜像 tag 分别是 `webscreen`（lite）与 `webscreen-full`，compose 只引用 full。
  4. **P2** 与 `build.yml`、`build-fpk.yml` 重复构建 Go 代码：一次 push 最多触发 9 次 Go 编译（7 平台 + android + linux/fpk），额度浪费且三处 Go 版本各自浮动。
  5. **P3** `FORCE_JAVASCRIPT_ACTIONS_TO_NODE24: true`（`:3-4`）是对旧 action 的兼容开关，checkout@v4/setup-go@v5 本身已适配，可删。
  6. **P3** 无 `concurrency`、无 `permissions`、无 `go vet`/`go test`。

### 3.4 三个 workflow 的共同缺失

- **无任何测试/静态检查**（P1）：仓库里没有 `*_test.go`，三套 workflow 也都没有 `go vet`、`gofmt -l`、`go test ./...`、Android `lint`、shell `shellcheck`。CI 只回答"能不能编译"，不回答"对不对"。
- **无版本一致性校验**（P2）：`manifest.version`、`app/build.gradle.kts` 的 `versionName`、`fnpack/app/.version`、git tag 四处靠人肉同步，已实测漂移。
- **无产物签名/校验和**（P3）：`build-fpk.yml:34-37` 只打印 sha256，不上传校验文件；APK 也不校验签名。
- **测试私钥入库**（P2）：`ci/signing/webscreen.p12.b64`（`git ls-files` 可见，模式 100644，密码 `webscreen`）——文档 `android-apk.md:208-209` 已声明"仅供测试"，但任何 fork 都能签出**同签名**的 APK，可对已安装用户做覆盖升级。建议挪到 Actions Secret，CI 里 base64 注入。

---

## 4. 安全专题（PIN / JWT / 命令注入）

### 4.1 空 PIN = 完全开放，且无警示

```go
// main.go:26-40
if *pin != "" {
    if len(*pin) != 6 { log.Fatal("PIN must be exactly 6 digits") }
    for _, ch := range *pin { if ch < '0' || ch > '9' { log.Fatal("PIN must contain only digits") } }
}
if *pin == "" {
    log.Println("Warning: Since v1.3.6, the default PIN is empty, which means no PIN is required to access the web interface.")
}
```

- APK：不填 PIN 是**默认路径**，UI 提示是"留空表示不需要 PIN"（`strings.xml:22`），没有任何"局域网任何人可操作你的手机"的警告；监听 `0.0.0.0`（`doc/android-apk.md:176` 也承认）。
- FPK：**根本没有 PIN 入口**——`cmd/main:80,82` 不传 `-pin`，`wizard/install:6-26` 只有运行用户一项。
- **P1**：结果就是投屏 + 触摸/按键/剪贴板控制这一整套高权限能力对局域网无认证暴露。建议：安装向导/应用设置提供 PIN，未设置时在 UI 与日志双重警告，或默认只监听 `127.0.0.1` + 网关。

### 4.2 JWT 密钥可预测、PIN 明文入日志

```go
// webservice/webmaster.go:48
wm.jwtSecret = []byte(time.Now().String())
// webservice/webmaster.go:130
log.Printf("PIN set to: %s", pin)
```

- **P1/P2**：HS256 密钥 = 进程启动时间字符串（秒级），可枚举（配合 `/healthz` 缺失更无从判断）；攻击者本地起一个实例即可用相近时间戳离线撞出密钥，伪造 `role=admin` 的 token。应使用 `crypto/rand` 32 字节。
- **P2**：PIN 明文写进 `webscreen.log`（FPK）与 APK 的内存日志/logcat → 任何能看日志的人直接拿到口令。应只打印 `len(pin)`。
- **P2**：`UnlockAttemptRecords` 是普通 map，`handleUnlock` 在并发请求下读写（`handleUnlock.go:27,37,43,59,71`）→ 并发写会触发 Go 运行时 `fatal error: concurrent map writes`，直接杀掉服务（等于远程 DoS）。需要 mutex 或 `sync.Map`。
- **P3**：解锁限流按 `c.ClientIP()`（`handleUnlock.go:25`），在网关/反代后所有客户端共享一个 IP，一个人试错会把所有人锁 10 分钟；记录永不清理（内存缓慢增长）；PIN 比较非常量时间（`req.PIN != wm.pin`）。

### 4.3 命令注入面

| 位置 | 形态 | 风险 |
|---|---|---|
| `fnpack/cmd/main:80,82` | `bash -c "… -port ${PORT}"`，`PORT` 来自环境变量 | **P2**：应用设置可写 → root 命令注入 |
| `WebScreenService.kt:112-127` | 字符串拼接 + `su -c` | **P2**：PIN 已校验，但设计上无转义 |
| `RootShell.kt:64` | `joinToString(" ")` 后交给 `su -c` | **P2**：同上 |
| `webservice/handleBacklight.go:161-193` | base64 包裹脚本再 `su -c` / `adb shell su -c` | ✅ 处理正确（注释里记录了踩坑过程），是本仓库里命令拼接做得最好的一处 |

### 4.4 统一网关缺失带来的暴露面

无网关 → 无 `X-Trim-Userid` 注入、无 HTTPS、无来源限制；`allUsers:false` 只限制桌面入口，连 8079 直接访问不受任何影响。

---

## 5. 功能清单表

| # | 功能 | 状态 | 依据 |
|---|---|---|---|
| 1 | Root 授权检测（`su -c id`） | 有缺陷 | `RootShell.kt:50-59` 检查逻辑正确，但 `run()` 超时失效会永久挂住（§1.5） |
| 2 | 启动 Go 服务（cp→chmod→exec） | 已实现正常 | `WebScreenService.kt:112-127`，`-local-root` 与 Go 侧 `IsLocalRootMode` 对齐 |
| 3 | 停止服务 | 有缺陷 | `WebScreenService.kt:167-187`：`destroy()` 只杀 su 包装、无确认闭环、残留靠 pkill |
| 4 | 前台服务保活 | 有缺陷 | SDK≥35 完全不启用（§1.3）；SDK 34 起按 `mediaPlayback → specialUse → 无类型` 依次试错 |
| 5 | 常驻通知（含停止动作） | 有缺陷 | 只在启动时发一次，退出不更新；35+ 仅普通通知 |
| 6 | 开机自启 | 有缺陷 | Android 15/16 上因 FGS 逻辑崩溃，自启不可用（§1.8） |
| 7 | 真实生命周期状态机 | 未实现 | 三套判据轮询（`MainActivity.kt:167-200` 等，§1.7） |
| 8 | 服务异常自动恢复 | 未实现 | `START_NOT_STICKY`（`:70`），无 `onTaskRemoved`/看护/重启 |
| 9 | 日志收集（内存 + logcat） | 体验不足 | 500 行、无时间戳、不落盘、不可导出（§1.10） |
| 10 | 访问地址展示 / 复制 | 已实现正常 | `NetUtils.kt:33-36` + `MainActivity.kt:116-121`；热点/多网卡场景可能选错（P3） |
| 11 | 端口配置与校验 | 未实现 | UI 只读显示，`Prefs.port` 无写入方（全仓库无 `port =` 赋值） |
| 12 | PIN 设置与校验（6 位） | 有缺陷 | 格式校验在 UI+Go 双份 ✓，但空 PIN 无警示、明文入日志、JWT 弱密钥（§4） |
| 13 | 开机自启开关持久化 | 已实现正常 | `Prefs.kt:17-19` + `MainActivity.kt:61-64` |
| 14 | 熄屏/背光控制 | 有缺陷 | `backlight.js:84-95` 仅在 `beforeunload` 恢复；无服务端兜底（§6.2） |
| 15 | 设备列表（USB/WiFi 归并、命名、状态机、事件） | 已实现正常 | `adbmanager.go`（`pollInterval=2s`、6 状态、`maxEvents=500`、`devices.json` 持久化） |
| 16 | RSA 授权重新请求 | 已实现正常 | `RescanUSB`（`adbmanager.go:637-662`）；但会无条件 `adb kill-server`（P2） |
| 17 | FPK 安装 + 向导（运行用户） | 已实现正常 | `wizard/install` + `install_callback` |
| 18 | FPK 启动（adb + webscreen） | 有缺陷 | 无陈旧进程/端口清理、无健康检查、`sleep 2` 判定（§2.3） |
| 19 | FPK 停止（SIGTERM→SIGKILL→兜底） | 有缺陷 | PID 路径可用；`pkill` 兜底无效（§2.3-1） |
| 20 | FPK `status` 返回 0/3 | 已实现正常 | `cmd/main:144-150`，但仅依据 PID 文件（P2） |
| 21 | FPK 升级（停→换→拉） | 有缺陷（P0） | `upgrade_init` 空、`upgrade_callback` 不拉起（§2.2） |
| 22 | FPK 端口可配置 | 有缺陷 | `webscreen_port` 生效于服务端，入口写死 8079（§2.4） |
| 23 | 日志轮转 / 上限 | 未实现 | 全仓库无轮转实现（§2.3-4） |
| 24 | 统一网关（`/app/webscreen`） | 未实现 | `ui/config` 用裸端口；`web.sock` 相关代码是僵尸逻辑 |
| 25 | 健康检查 / 版本暴露 | 未实现 | Go 无 `/healthz`，`fnOS status` 只看 PID |
| 26 | Docker 部署（lite/full） | 有缺陷 | `PIN=DISABLED` 直接崩溃（§7 P0）、端口 8081 与文档 8079 不一致 |
| 27 | CI 出 APK | 已实现正常 | 静态判断可构建；产物仅 debug |
| 28 | CI 出 FPK | 已实现正常 | 静态判断可构建；无 tag 触发 |
| 29 | CI 自动发布 Release | 未实现 | `go.yml:62-65` 已移除 release job |
| 30 | CI 测试 / 静态检查 | 未实现 | 三个 workflow 均无 |

---

## 6. 关键机制专题

### 6.1 服务异常退出后是否自动恢复？

**否。** 证据链：

1. `onStartCommand` 返回 `START_NOT_STICKY`（`WebScreenService.kt:70`）→ 系统不会重建服务。
2. 进程退出只在 monitor 线程里记一行日志（`WebScreenService.kt:153-156`），**不重启、不改通知、不恢复背光**。
3. `RootShell`/`su` 失败也走 `fail()`（`:189-193`）→ 只写 `lastError`，用户看到的可能是几秒前的"For[ground]…"日志。
4. 无 `WorkManager`/`AlarmManager`/外部看护脚本（APK 侧）；FPK 侧也无看护（`cmd/main` 只在被调用时动作）。
5. 若 Go 进程活着而 App 进程被杀（35+ 常见），服务照样在跑，但界面/通知都消失，用户无法感知。

### 6.2 开屏/熄屏与背光恢复

后端逻辑（`webservice/handleBacklight.go:26-73`）设计得不错：关屏前记录每个 `/sys/class/backlight/*/brightness` 原值与 `max_brightness` 到 `/data/local/tmp/webscreen_backlight_prev`，恢复时优先写回原值、缺失才写 max，并用 `WEBSREEN_BACKLIGHT_OK` 作为成功标记。问题在**恢复的触发时机**：

```javascript
// public/static/capabilities/backlight.js:84-95
window.addEventListener('beforeunload', () => {
    if (!screenOff) return;
    const body = JSON.stringify({ serial: deviceSerial(), off: false });
    try {
        if (navigator.sendBeacon) {
            navigator.sendBeacon('/api/screen/backlight', new Blob([body], { type: 'application/json' }));
        } else { fetch(...keepalive...) }
    } catch (e) { /* ignore */ }
});
```

- 只有 `beforeunload` 一个触发点；`pagehide`、`visibilitychange`、WS 断开、浏览器崩溃/被系统杀、手机锁屏、服务端重启、App 被杀——**都不会恢复**。`sendBeacon` 在移动端被杀进程时也可能不发送。
- 服务端自身没有任何兜底：`handleScreenWS` 的 `defer`（`handleScreen.go:134`）只 `MarkStreaming(false)`，不恢复背光；进程退出无 `defer` 恢复。
- 后果：一旦流程中断，手机背光停在 0，**看起来像变砖**，只能重启设备或手工 `echo N > /sys/class/backlight/*/brightness`。这是 P1。
- 建议：①服务端在 WS 关闭 / 设备断连 / 进程退出（`signal.NotifyContext` 的 `defer`）时统一恢复；②前端 `pagehide` 兜底；③重启后启动时清理 `webscreen_backlight_prev` 并恢复；④UI 上显示"当前黑屏"状态并从服务端读取，而不是前端局部变量（`backlight.js:15`，刷新页面即丢失）。

### 6.3 端口与 PID 的"有效性"检查

- APK：无端口配置；`ss` 探测可能不存在（§1.4）。
- FPK：`check_process` 只有 `kill -0`（`cmd/main:30-32`），不校验命令身份，PID 复用会误判；`status` 不检查端口是否真被本进程监听；`start` 不看端口。
- 统一建议：`/healthz` 返回 `{version, pid, port, uptime, devices, pin_enabled}`，`status` 先 `curl --max-time 2` 再回退 PID，`start` 前清理"命令行匹配 `<TRIM_APPDEST>/bin/webscreen`"的陈旧进程（用 `pgrep -f '[w]ebscreen -host'` 或记录启动时间）。

---

## 7. 问题清单（按严重度）

> 格式：**编号｜文件:行号｜描述｜影响｜建议**。所有行号以本仓库当前 HEAD 为准。

### P0（3）

**P0-1 FPK 升级静默失效**
- 位置：`fnpack/cmd/upgrade_init:1-5`、`fnpack/cmd/upgrade_callback:13-18`（关键行 16）
- 证据：

```bash
# upgrade_init 全文
#!/bin/bash
### This script is called before the user upgrades the application.
exit 0

# upgrade_callback:13-18
chmod +x "${TRIM_APPDEST}/bin/webscreen" 2>/dev/null || true
chmod +x "${TRIM_APPDEST}/bin/adb" 2>/dev/null || true
rm -f "${TRIM_APPDEST}/web.sock" "${TRIM_PKGVAR}/app.pid"
log_msg "应用升级回调执行完成（数据已保留）。"
```
- 影响：升级时旧 webscreen 进程不停（旧 inode 继续运行、继续占 8079），PID 文件被删 → `status` 返回 3、应用中心显示"已停止"；用户再点启动 → 新实例 bind 失败 → `gin.Run` 返回错误 → `log.Fatalf` 退出 → **表现为"升级了但功能没变 / 升级后起不来"**，且无法在界面内自愈。
- 建议：`upgrade_init` 调 `main stop` + 按端口兜底 kill + 删 PID；`upgrade_callback` 调 `main start` 并轮询 `/healthz` 确认新版本号。

**P0-2 FPK 停止/卸载的 `pkill` 兜底匹配不到进程**
- 位置：`fnpack/cmd/main:82,121-122`、`fnpack/cmd/uninstall_init:6`
- 证据：

```bash
# 启动：exec ./webscreen → argv[0] == "./webscreen"
bash -c "cd ${BIN_DIR} && exec ./webscreen -host 0.0.0.0 -port ${PORT}" >> "${APP_LOG}" 2>&1 &
# 兜底：匹配绝对路径，必然 0 命中
pkill -f "${BIN_DIR}/webscreen" 2>/dev/null || true
```
- 影响：PID 文件是唯一可靠停止手段。一旦 PID 丢失（升级回调就删、安装回调也删、人工误删、崩溃后重装），残留进程永远清不掉，端口一直被占；卸载后 webscreen 仍在跑。
- 建议：`pkill -f '[w]ebscreen -host 0.0.0.0'`，或启动时把绝对路径写进 `exec -a`/包装脚本；停止后 `ss` 验证端口已释放。

**P0-3 `docker-compose.yml` 的 `PIN=DISABLED` 导致容器启动即退出**
- 位置：`docker-compose.yml:30`、`docker/full/entrypoint.sh:56`、`docker/lite/Dockerfile:18`、`main.go:27-36`
- 证据：

```yaml
# docker-compose.yml:27-30
environment:
  - GIN_MODE=release
  - PORT=8081
  - PIN=DISABLED
```
```go
// main.go:27-30
if *pin != "" {
    if len(*pin) != 6 { log.Fatal("PIN must be exactly 6 digits") }
```
- 影响：`-pin DISABLED` → `log.Fatal` → 容器退出 → `restart: unless-stopped` 无限重启；该部署方式完全不可用，且日志里只有一句 `PIN must be exactly 6 digits`。
- 建议：改为 `PIN=` 空值（但要提示无认证风险）或 6 位数字；`main.go` 对 `PIN=DISABLED` 这类"关闭认证"意图给专门提示而非 Fatal。

### P1（14）

**P1-1 Android 15/16 开机自启必然崩溃（FGS 逻辑矛盾）**
- 位置：`WebScreenService.kt:52-61`、`321-344`、`AndroidManifest.xml:34-41`、`BootReceiver.kt:22`
- 证据：SDK≥35 分支不调用 `startForeground`；`start()` 先 `context.startService()`（后台必抛）再 `startForegroundService()`（要求 5s 内 `startForeground`）。
- 影响：`RemoteServiceException` 杀进程，自启功能不可用；同时 35+ 无前台保护、无 FGS 通知。
- 建议：BootReceiver 里直接 `startForegroundService` 并在 `onStartCommand` 首行无条件 `startForeground`（用 `specialUse` 或 `connectedDevice`）；把 `mediaPlayback` 从候选里去掉。

**P1-2 前台服务类型声明与实现不一致**
- 位置：`AndroidManifest.xml:37,39-40`；`WebScreenService.kt:262-267`
- 说明：声明 `mediaPlayback|specialUse`，实际 35+ 不用、34+ 先试 `mediaPlayback`（语义不符，Play 审核会拒）；缺少 `connectedDevice` 类型与 `FOREGROUND_SERVICE_CONNECTED_DEVICE` 权限。
- 建议：只声明 `specialUse`（+ 正确 subtype）或 `connectedDevice`；删除 `FOREGROUND_SERVICE_MEDIA_PLAYBACK`。

**P1-3 UI 靠轮询 `/proc` + `su pgrep` 修正状态，三套判据互相矛盾**
- 位置：`MainActivity.kt:167-200`、`ServerState.kt:63-79`、`WebScreenService.kt:351-357`
- 影响：Android 10+（部分 9）`/proc` 跨 uid 不可读，root 进程大概率扫不到 → 界面误报"已退出"；`running` 缓存死亡即丢；没有真实生命周期回调。
- 建议：服务内维护状态机（`IDLE → STARTING → RUNNING → STOPPING → FAILED`），通过 `bindService`/广播/Room/`DataStore` 暴露给 Activity；用 `/healthz` 或 `Process.waitFor` 作为唯一真相。

**P1-4 `RootShell.run` 超时机制失效，可永久阻塞**
- 位置：`RootShell.kt:67-73`
- 说明：`waitFor(timeout)` 之后、判断 `finished` 之前就 `readText()`；子进程不退出时永久阻塞，`timeoutSeconds` 无效。
- 影响：Magisk/KernelSU 弹窗不响应、`su` 卡死时，`checkRoot` 线程永久占用，`rootCheckInFlight` 不复位 → 启动按钮永久禁用。
- 建议：先异步读流再 `waitFor`；超时立刻 `destroyForcibly()` 并关闭流；用 `CoroutineScope` + `withTimeout`。

**P1-5 停止流程无闭环，残留无法自愈**
- 位置：`WebScreenService.kt:167-187`、`MainActivity.kt:110-114`
- 说明：`destroy()` 杀的是 `su` 包装；随后 `pkill` 依赖 `[w]ebscreen/webscreen` 模式（这个模式本身有效），但没有"停止后验证端口释放"；UI 立即置为 stopped。
- 建议：stop 后轮询 `/proc`/`ss` 最多 N 秒，失败回滚 UI 并提示，必要时 `kill -9` 并清 PID。

**P1-6 FPK 永远没有 PIN（局域网完全开放）**
- 位置：`fnpack/cmd/main:80,82`、`fnpack/wizard/install:6-26`、`main.go:38-40`
- 说明：启动命令只有 `-host 0.0.0.0 -port`，向导无 PIN 字段。
- 影响：任何能访问 NAS 8079 的人可投屏并注入触摸/按键/剪贴板 —— 高权限暴露。
- 建议：向导或应用设置提供 6 位 PIN（空值需二次确认 + 警告）；考虑默认只监听 `127.0.0.1` 并走统一网关。

**P1-7 FPK 日志被清空、无上限、无轮转**
- 位置：`fnpack/cmd/main:70`；`fnpack/cmd/main:5-6`（两个日志文件）
- 影响：崩溃证据被下一次启动抹掉；长期运行 `webscreen.log`（Gin 访问日志 + scrcpy 输出）可涨到 GB 级，写满 `@appdata` 分区，且可能连累同卷其它应用。
- 建议：单文件 5 MiB 上限 + 原地 tail-trim（不能 `mv`，会丢 fd）；把 `main.log` 也纳入；启动时轮转而不是清空。

**P1-8 `config_callback` 硬编码 `cmd/main` 路径并吞掉所有错误**
- 位置：`fnpack/cmd/config_callback:9-10`
- 影响：改端口"保存成功但没生效"，日志里连一行错误都没有。
- 建议：候选路径探测（`$FILEDIR/main` / `$APPDEST/../cmd/main` / `/var/apps/<app>/cmd/main`），失败写 `$TRIM_TEMP_LOGFILE` + 非零退出。

**P1-9 背光恢复只有 `beforeunload` 一个触发点**
- 位置：`public/static/capabilities/backlight.js:84-95`、`webservice/handleBacklight.go:198-222`
- 影响：浏览器崩溃/手机锁屏/服务重启/App 被杀后，受控设备背光停在 0，看起来"变砖"。
- 建议：服务端 WS 断开/进程退出时恢复；前端加 `pagehide`；启动时清理 `webscreen_backlight_prev`。

**P1-10 空 PIN 无风险提示 + PIN 明文日志 + JWT 密钥可预测**
- 位置：`strings.xml:22`、`doc/android-apk.md:176`、`webmaster.go:48,130`
- 影响：无认证暴露；口令泄漏；token 可伪造。
- 建议：`crypto/rand` 生成密钥；PIN 只打印长度；未设 PIN 时 UI/日志双重警告。

**P1-11 `UnlockAttemptRecords` 并发 map 无锁（可远程打崩服务）**
- 位置：`webservice/handleUnlock.go:27,37,43,59,71`
- 影响：并发 PIN 尝试触发 `fatal error: concurrent map writes`，进程直接退出（配合 §6.1 无自动恢复 → 投屏中断）。
- 建议：加 `sync.Mutex`，或限流改用 `golang.org/x/time/rate`。

**P1-12 CI 无测试 / 无静态检查**
- 位置：`.github/workflows/build.yml`（全文）、`build-fpk.yml`（全文）、`go.yml`（全文）
- 建议：加 `go vet ./...`、`go test ./...`、`gofmt -l`、`shellcheck fnpack/cmd/* scripts/*.sh`、Android `lint`。

**P1-13 CI 无 Release 发布链路**
- 位置：`go.yml:62-65`（注释说明 release job 被删）、`build.yml:84-89`、`build-fpk.yml:39-44`
- 影响：tag 推送不会产出 Release 资产；README 承诺的"Release 里两个文件"靠手工，易漏/版本错。
- 建议：tag 触发时下载 APK/FPK artifact，用 `softprops/action-gh-release` 上传，并在上传前校验 `manifest.version`/`versionName`/tag 三者一致。

**P1-14 FPK 启动无陈旧进程/端口清理、无健康检查，`status` 仅凭 PID 文件**
- 位置：`fnpack/cmd/main:34-44`、`62-97`（尤其 `87-93`）
- 证据：

```bash
status() {
    if [ -f "${PID_FILE}" ]; then
        pid=$(head -n 1 "${PID_FILE}" | tr -d '[:space:]')
        if [ -n "${pid}" ] && check_process "${pid}"; then return 0; fi
        rm -f "${PID_FILE}"
    fi
    return 1
}
# 启动成功后只做：sleep 2 + kill -0
sleep 2
if ! check_process "${pid}"; then
    log_err "webscreen 启动失败（PID ${pid} 意外退出）。"
```
- 影响：与 P0-1/P0-2 叠加后，一旦 PID 文件与实际进程不一致（升级删 PID、卸载残留、崩溃后重装），`status` 谎报"未运行"、`start` 不清理旧进程 → 新实例 `gin.Run` 端口冲突 `log.Fatalf` 退出 → "启动失败（PID 意外退出）"，而错误日志里看不出真正原因是端口被占。同时"进程活着"不等于"HTTP 可用"（adb 卡死、`app_process` 起不来都会出现假 Running）。
- 建议：`start` 前用 `pgrep -f '[w]ebscreen -host'` 清理陈旧实例、用 `ss`/端口探测确认 8079 空闲；`start` 后用 `curl --max-time 2 http://127.0.0.1:${PORT}/healthz` 轮询确认；`/healthz` 返回版本号。

### P2（18）

| 编号 | 位置 | 描述 | 影响 |
|---|---|---|---|
| P2-1 | `AndroidManifest.xml:43-51` | 声明 `LOCKED_BOOT_COMPLETED` 但未 `directBootAware`，解锁前也读不到 `Prefs` | 该分支永不生效 |
| P2-2 | `WebScreenService.kt:104-110` | 端口占用检查依赖 `ss`，部分 Android 镜像不提供该命令（需真机确认） | 检查静默失效，残留实例导致启动失败时无提示 |
| P2-3 | `WebScreenService.kt:122-127` | `cp -f` 覆盖运行中的可执行文件（`ETXTBSY` 或产生双实例） | 停止→立即启动、崩溃残留时启动失败 |
| P2-4 | `WebScreenService.kt:70,73-78` | `START_NOT_STICKY` + `onDestroy` 只写日志 | 服务被杀不恢复；无 `onTaskRemoved` |
| P2-5 | `WebScreenService.kt:130` | 启动前就 `setRunning(true)` | UI 假成功闪烁 |
| P2-6 | `WebScreenService.kt:296-303` | 通知只在启动时更新，退出不取消不改文案 | 通知长期显示"运行中"，误导用户 |
| P2-7 | `ServerState.kt:30,81` | `setRunning` 的 `pid` 参数未用；`startTime`/`exitCode`/`deviceSummary` 只写不读 | 状态字段形同虚设，无法展示运行时长/退出码 |
| P2-8 | `fnpack/cmd/main:10,80,82` | `webscreen_port` 未校验直接拼进 `bash -c` | root 命令注入 / 非法端口导致启动失败 |
| P2-9 | `fnpack/cmd/main:34-44` | `status` 只看 PID 文件 + `kill -0`，不校验进程身份/端口 | PID 复用/僵尸时误报；升级后状态错乱 |
| P2-10 | `fnpack/manifest:1-12` | 缺 `service_port`/`checkport`/`ctl_stop`/`os_min_version` | 无端口预检、无 `TRIM_SERVICE_PORT`、旧系统可装但起不来 |
| P2-11 | `fnpack/app/ui/config:8` | `"port": "8079"` 写死，与 `webscreen_port` 脱钩 | 改端口后桌面入口打不开（与 doc §3 矛盾） |
| P2-12 | `fnpack/app/ui/config:1-13` + `fnpack/cmd/main:132` | 无 `gatewayPrefix`/`gatewaySocket`，却删从未创建的 `web.sock` | 远程 HTTPS 访问被混合内容拦截；僵尸代码掩盖缺失 |
| P2-13 | `fnpack/wizard/install:16-18` + `fnpack/config/privilege:1-5` + `fnpack/cmd/main:79-82` | "普通用户"选项依赖 `su webscreen`，失败静默回退 root | 向导选择无效，用户误以为已降权 |
| P2-14 | `fnpack/cmd/main:49-60` | adb 标记先写后启动；用 `ss` 判断 5037（`ss` 缺失即误判）；不校验 adb 版本 | 失败也留标记；`ss` 缺失时误判；旧 adb 复用 |
| P2-15 | `fnpack/cmd/uninstall_init:6-8` | pkill 无效 + 删标记但不 `adb kill-server` | 卸载后残留 webscreen 与 root adb server（占 5037） |
| P2-16 | `scripts/build-fpk.sh:52-56` | 在仓库目录 `fnpack build`、不校验 `Packing successfully`、不清旧包 | 目录 ACL 污染；失败时把旧包当新包发布 |
| P2-17 | `.github/workflows/build.yml:57-62,82` | `sdkmanager` 与 `unzip -l \| grep` 都用 `\|\| true` 吞错 | SDK 缺失、lib 未打进 APK 都能"绿"，发出坏包 |
| P2-18 | `webservice/android/adbmanager.go:257-268,637-662` | `runADB` 无超时；`RescanUSB` 无条件 `adb kill-server` | adb 卡死时设备轮询 goroutine 永久阻塞；影响同机其它使用 adb 的程序（与 `cmd/main` 的"仅关自己启动的 adb"策略矛盾） |

### P3（15）

| 编号 | 位置 | 描述 |
|---|---|---|
| P3-1 | `AndroidManifest.xml:22` | `tools:targetApi="34"` 放在 `<application>` 上无实际意义，应放在 `service` |
| P3-2 | `AndroidManifest.xml:13` | 声明 `WAKE_LOCK` 但代码从不 `acquire`（`grep WakeLock` 为空） |
| P3-3 | `MainActivity.kt:45` | `FLAG_KEEP_SCREEN_ON` 只对前台 Activity 有效 |
| P3-4 | `MainActivity.kt:99-104,141-150` | PIN 校验在 `onStartClicked` 与 `startServerNow` 重复两份 |
| P3-5 | `MainActivity.kt:237-243` | 日志按行数变化刷新，内容变而行数不变时不刷新 |
| P3-6 | `MainActivity.kt:247-255` | 通知权限被拒后无任何提示 |
| P3-7 | `strings.xml:17` | `address_hint` 与地址同值，未运行时也显示可用地址 |
| P3-8 | `activity_main.xml:78-85` | 端口 TextView 硬编码 `"8079"`；无端口编辑控件 |
| P3-9 | `Prefs.kt:9-11` | `port` setter 无调用方（死代码），端口不可配置 |
| P3-10 | `app/build.gradle.kts:39-41` | `targetSdk 34` 已低于 Play 2025+ 要求；`versionName` 硬编码 |
| P3-11 | `app/build.gradle.kts:10-22` | `versionCode` 依赖 git 深度，浅克隆回落 1 |
| P3-12 | `fnpack/app/.version:1` | `1.1.2` 与 manifest `1.2.15` 不一致，且会被打进 `app.tgz` |
| P3-13 | `fnpack/cmd/main:23,27` + `install_callback:7-9` + `upgrade_callback:7-9` + `config_callback:6-7` | `log_msg`/`log_err` 在三个脚本里重复定义三次，`config_callback:6-7` 又内联写一遍；`TRIM_PKGVAR` 空时写 `/info.log` |
| P3-14 | `docker-compose.yml:29` + `docker/full/Dockerfile:25` | `PORT=8081` 与 `EXPOSE 8079`、文档 8079 不一致；`PIN=123456` 弱口令 |
| P3-15 | `docker/full/Dockerfile:10-12` + `docker/full/entrypoint.sh:42,49` | `appuser` 免密 sudo 等价 root；`chmod 777 seatd.sock`；seatd 无健康检查 |

---

## 8. 缺失能力清单

| 能力 | 现状 | 影响 / 建议 |
|---|---|---|
| **服务状态机** | 无。三套轮询判据（§1.7） | 界面状态不可信、升级/停止后需人工纠正。建议服务内 `StateFlow` + 持久化 + `bindService` |
| **诊断导出** | 无 | 用户报障只能截图。建议一键导出：设备信息（`Build`）、Prefs、内存日志、logcat 片段、`/healthz`、`ss`、`getprop` 摘要为 zip/分享 |
| **IP 显示** | APK ✅（`NetUtils`）；FPK 设备列表有 WiFi 地址；服务自身监听地址无处可查 | FPK 控制台/健康检查应显示 `0.0.0.0:8079`、实际网卡 IP、访问 URL |
| **连接数** | 无 | 无法判断"有没有人在看/在控"，也无法做并发上限。建议 `/api/status` 暴露 WebRTC peer 数、WS 数 |
| **日志页面** | APK 有内存日志区；FPK 无 `/api/logs` | NAS 上只能 `trim-cli` 或 SSH 看文件，且文件还会被清空（P1-7）。建议加 `/api/logs?lines=` + 前端页 |
| **健康检查 / 版本暴露** | 无 `/healthz` | 升级是否生效无法一眼确认；`status` 只看 PID。建议 `/healthz` 返回 `version/pid/port/uptime/pin_enabled/devices` |
| **自动恢复 / 看护** | 无 | 服务崩溃需人工重启。建议 APK 侧 `onTaskRemoved` + 重启策略；FPK 侧看护脚本或 `cmd/main start` 幂等自愈 |
| **RxJS/前端错误上报** | 无 | 浏览器侧失败只在 console |
| **多用户/鉴权分级** | 无（PIN 即全部权限） | 任何人拿到 PIN 即获得完整控制（含 UHID 键盘） |
| **审计日志** | 无 | 谁在何时连接/操作无记录 |
| **CI 测试/发布** | 无（P1-12/13） | 回归靠真机；发布靠手工 |

---

## 9. 文档一致性核对

### 9.1 `doc/android-apk.md` vs 代码

| 文档位置 | 文档声称 | 代码事实 | 结论 |
|---|---|---|---|
| `:89-90` | "服务跑在前台 Service 里：关掉 Activity 或关掉浏览器都不会停；屏幕熄灭也能继续（Android 14+ 使用 `specialUse` 类型的前台服务）" | `WebScreenService.kt:52-61` SDK≥35 **不启用前台服务**；`:262-267` 34 先试 `mediaPlayback` 再 `specialUse`；无 `WakeLock`；`START_NOT_STICKY` | ❌ **不一致**（3 处：不是前台服务、类型不是 specialUse、熄屏无保活） |
| `:92` | "已修复的两个上游 bug" | 下文列了 3 个（`:97`、`:120`、`:134`） | ❌ 表述不一致（计数错误） |
| `:80` | "App 用 `su -c id` 检测，只有拿到 `uid=0(root)` 才启用启动按钮" | `RootShell.kt:50-59` 用 `run(["id"])`（等价 `su -c id`），`contains("uid=0")` | ✅ 基本一致（判定方式偏宽松，见 P2） |
| `:84` | "可选：填 6 位 PIN" | `MainActivity.kt:99-104` + `main.go:27-36` 双端校验 6 位数字 | ✅ 一致；但未提示空 PIN 风险 |
| `:89` / `:176` | "监听 0.0.0.0，局域网内其它设备可以访问" | `WebScreenService.kt:115` `-host 0.0.0.0` | ✅ 一致，但无安全警告 |
| `:54-62` | "它做了三件事"（构建、装 jniLibs、出包） | `build.yml` 共 9 步（含签名恢复、JDK、Gradle、SDK、artifact 校验） | ⚠️ 不完整（漏了签名密钥与 SDK 安装） |
| `:41` | "设备列表里会多出一台「本机」设备（用 `ro.product.model` 命名）" | `webservice/android/connect.go:26-34` local 分支 + `scrcpy.LocalDeviceName()` | ✅ 一致 |
| `:32-36` | 本机模式写 `scrcpy-server` 到 `/data/local/tmp/webscreen/`、`app_process64 … com.genymobile.scrcpy.Server`、`uhid` 组修复 | `sdriver/scrcpy/local.go:156-200`（`AID_UHID=3011`、`SysProcAttr` 保留组） | ✅ 一致 |
| `:192-198` | 未验证：音频/鼠标/键盘/触摸/剪贴板 | 与代码现状相符 | ✅ 诚实 |
| `:208-209` | `ci/signing/webscreen.p12.b64` 是测试密钥 | 文件存在、口令 `webscreen`、证书至 2054 | ✅ 一致（但仍是供应链风险） |
| `:184-190` | 真机已验证端到端投屏 | 无法静态验证 | ⚠️ 需真机复验 |

### 9.2 `doc/fnos-fpk.md` vs 代码

| 文档位置 | 文档声称 | 代码事实 | 结论 |
|---|---|---|---|
| `:54` | "控制台 → `http://<NAS>:8079/console`（已验证可经飞牛远程访问，无需额外反代）" | `app/ui/config:1-13` 写死 `protocol=http, port=8079`，无网关；fnOS 面板 HTTPS 时 iframe 会被混合内容拦截 | ❌ **存疑/不一致**：`/console` 路由本身存在（`webmaster.go:96-98`），但"远程无需反代"缺依据 |
| `:55` | "8079 可用应用设置项 `webscreen_port` 覆盖；改后 `config_callback` 会自动重启生效" | `cmd/main:10` 读该变量 ✓；`config_callback:9-10` 硬编码路径且吞错，`ui/config:8` 端口写死 | ❌ **部分不一致**（服务端可改、入口不可改、重启可能不执行） |
| `:36-37` | CLI `install-fpk` 对已存在 appname 一律拒绝（10236） | 与 fnOS 平台行为一致（skill 实测记录） | ✅ |
| `:48` | 设备数据在 `$TRIM_PKGVAR`，升级/重装不丢 | `cmd/main:13` `webscreen_datadir` + `adbmanager.go:137-148` | ✅ |
| `:56-58` | 启动确保 adb、以 bin 为工作目录；停止 SIGTERM→SIGKILL、清理 scrcpy 残留；仅关自己启动的 adb；状态 0/3 | `cmd/main:49-60,62-135,144-150` | ⚠️ 大部分 ✓；"清理残留"仅对 scrcpy 有效，webscreen 的 `pkill` 无效 |
| `:62-75` | 设备管理：`adbmanager.go`、USB 热插拔 2s、6 状态、事件日志、改名/断开/重连 | `adbmanager.go:35-36,188-206,469-500` 等 | ✅ 一致 |
| `:85-89` | RSA 授权由手机侧弹窗、`POST /api/adb/usb/rescan` 先 `adb reconnect device` 再兜底重启 server | `adbmanager.go:637-662` | ✅ 一致 |
| `:93-98` | 以 root 运行、`install_callback` 探测 `/dev/bus/usb`、包内 adb 由 `cmd/main` 启动、`GetADBPath` 顺序 | `config/privilege:1-5`、`install_callback:26-30`、`cmd/main:49-60`、`utils/adb.go:30-40` | ✅ 一致 |
| `:100-108` | 数据/日志路径表 | 路径都正确；但 `webscreen.log` 每次启动被清空（`cmd/main:70`），`info.log` 无轮转 | ⚠️ 路径对、生命周期未写清 |
| `:118-124` | "脚本做四件事"（构建、下 adb、生成图标、fnpack） | `build-fpk.sh` 实际 5 步（多一步权限修正） | ⚠️ 计数不符（P3） |
| `:115` | 产物 `fnpack/webscreen.fpk` | fnpack 输出 `<appname>.fpk` | ✅；但 `:29`/`:21` 又写 `webscreen_<version>.fpk`，命名前后不一 |
| `:126-127` | 云编译 artifact `WebScreen-fpk` | `build-fpk.yml:39-44` | ✅ |
| `:143` | 仅 x86_64 | `manifest:5 platform=x86` + linux/amd64 二进制 | ✅ |
| `:148-150` | 应用中心版本号是安装时写入的、热更不改 | 与实现/CI 现状一致 | ✅ |
| `:151-152` | H.265 自动回退 H.264 并提示 | `handleScreen.go:66-74,129-131` | ✅ |
| `:155` | 手机端 APK 不使用本应用的 ADB Manager | `webmaster.go:140-142` local 模式不 `Start()`；`connect.go:26` 走 local 分支 | ✅ 基本一致 |
| `:146-147` | 可隐藏"本机桌面"、离线设备保留、可移除 | `utils/features.go:9-20`、`apiDevices.go:29-45`、`apiADB.go:78-90` | ✅ |

### 9.3 README 与其它文档

| 位置 | 问题 |
|---|---|
| `README.md:102` | "默认端口 8079，可用 `-port 8080` 指定" —— 二进制默认是 8081（`main.go:20`），只有 APK 显式传 8079 |
| `README.md:34` | "离开页面自动恢复，不会把设备留在黑屏" —— 仅 `beforeunload` 一个触发点（§6.2） |
| `README.md:19,65,72` | 全部写 8079，与 `docker-compose.yml:29` 的 8081 冲突 |
| `doc/fnos-fpk.md:29` | 示例文件名 `webscreen-1.1.0.fpk` 与 §7 的 `webscreen.fpk` 不一致 |
| `doc/android-apk.md:54` | 声称 workflow "做了三件事"，实际 9 步（§9.1） |

---

## 10. 两种部署方式的重复与统一建议

同一套能力在两端各写一遍，且已经开始漂移：

| 能力 | APK（Kotlin） | FPK（bash + Go） | 漂移点 |
|---|---|---|---|
| 启动 Go 服务 | `WebScreenService.kt:112-127`（`su` + `-local-root`） | `cmd/main:62-97`（直接 exec + `-host/-port`） | 端口默认值、是否传 PIN、是否清理残留、是否等待健康检查，全不同 |
| 停止服务 | `WebScreenService.kt:167-187`（`destroy` + pkill 两个模式） | `cmd/main:99-135`（PID + pkill 一个模式 + adb 标记） | pkill 模式不同；adb 处理只在一端 |
| 日志 | 内存 500 行 + logcat（`ServerState`） | 两个文件、无轮转、启动清空（`cmd/main:5-6,70`） | 生存期、轮转、可导出性完全不同 |
| 状态判定 | 缓存 + `/proc` + `su pgrep`（三套） | PID 文件 + `kill -0` | 判断依据不同、都可能误判 |
| 背光脚本 | Go 端 base64 包裹（`handleBacklight.go:26-73`） | 与 APK 共用同一份 Go 代码（`-local-root` 分支） | ✅ 这是唯一被真正统一的部分 |
| PIN | UI + Prefs，可空 | 完全没有 | FPK 缺失 |
| 版本号 | `gradle versionName=1.2.15` + git count | `manifest 1.2.15` + `.version 1.1.2` | 四处人工同步 |

**统一建议**（按投入产出排序）：

1. **抽一个 `deployMode` 抽象**：Go 侧已经有 `utils.IsLocalRootMode()`，把它扩展成 `Mode{LocalRoot, HostADB, FPNAS}`，把「端口默认值、是否启用 ADB Manager、是否需要 PIN、健康检查端点」收敛到一处配置，而不是在 Kotlin / bash / Go 三处各写一份。
2. **状态唯一真相 = `/healthz`**：Go 加 `/healthz`（`version/pid/port/uptime/pin_enabled/devices/connections`），APK 通过 HTTP 轮询它（替代 `/proc` 扫描），FPK 的 `status` 用 `curl --max-time 2` 判定（替代 PID 文件），两端一次改完。
3. **启停逻辑下沉到 Go 的 `-self-check`/`-signal` 子命令**：APK 的 `RootShell` 超级命令与 `cmd/main` 的 bash 拼接都在重复"mkdir/cp/chmod/exec/kill/端口检查"，改成 `webscreen --daemon start|stop|status` 后两端只需转发参数。
4. **日志统一**：Go 内部用 `log/slog` 写文件 + 内置 `tail-trim` 轮转（调用点与 skill 规则 #17 一致：启动、停止、每 60s 看护），APK 侧改为读该文件（`/data/local/tmp/webscreen/webscreen.log`）而不是只截 stdout；两端共享同一份轮转实现。
5. **配置校验共享**：端口范围、PIN 6 位数字、空 PIN 警告，写成一个 Go 校验函数 + 一个 Kotlin 薄包装，避免两端各校验一次还各不相同。

---

## 11. 修复优先级路线图

| 优先级 | 动作 | 覆盖问题 |
|---|---|---|
| 立即（P0） | 实现 `upgrade_init` 停服务 + `upgrade_callback` 拉起并健康检查；修正 pkill 匹配；修 `docker-compose` 的 PIN | P0-1/2/3 |
| 本周（P1） | 前台服务改造（无条件 `startForeground` + `specialUse`/`connectedDevice`，删 `mediaPlayback`）；BootReceiver 走 `startForegroundService`；`RootShell` 超时修复；FPK 向导加 PIN；日志轮转；`config_callback` 路径探测；背光服务端兜底；JWT 密钥随机化；`handleUnlock` 加锁 | P1-1…P1-11 |
| 本月（P1/P2） | `/healthz` + 版本号；状态机（`StateFlow` + `bindService`）；`service_port`/端口校验；CI 加 vet/test/lint；tag 发布 Release | P1-12/13、P2-8/9/10 |
| 迭代（P2/P3） | 统一网关（Unix socket + `gatewayPrefix`）；诊断导出；日志页面；连接数；`.version` 清理；文档全面对齐 | 其余 |

---

### 附：审计过程中实际执行过的验证（只读）

- `git log` / `git ls-files -s`：确认 HEAD、脚本执行位（`cmd/*` 均 100755）、签名文件入库。
- `base64 -d ci/signing/webscreen.p12.b64` + `keytool -list -v`：签名密钥有效（PKCS12、别名 `webscreen`、口令 `webscreen`、有效期至 2054-02-22）。
- 解码 PNG 头：`ICON.PNG` 64×64、`ICON_256.PNG` 256×256、`ui/images/icon_{64,256}.png` 尺寸正确。
- `grep` 全仓库：无 `WakeLock` 使用、无 `*_test.go`、无 `healthz`、无日志轮转实现、`8079` 出现 21 处。
- 未执行：Go 编译、Gradle 构建、fnpack 打包、真机运行（环境无对应工具链，且任务要求只读审计）。

---

## 附录 B：并行开发中的未提交改动（截至 2026-11-03 15:05 快照，未审计）

> 这些文件在审计期间由另一条工作线创建/修改，**不在本报告结论范围内**。此处只做快照，便于判断哪些已列问题可能被覆盖、哪些仍是空白。

| 文件 / 状态 | 时间 | 从代码结构看**意图** | 本报告中可能被覆盖的条目 |
|---|---|---|---|
| `webservice/health.go`（新增，12.4 KB） | 14:57 | `AppVersion = "1.4.0"` + `ServerState`（`STOPPED/STARTING/RUNNING/DEGRADED/RECOVERING/STOPPING/ERROR`）+ 组件健康（`http/adb/devices/scrcpy/video/audio`）+ `healthRegistry` | §1.7 状态机、§8 `/healthz` 与版本暴露、P2-7 |
| `webservice/supervisor.go`（新增，7.2 KB） | 15:02 | 每 2s 巡检、关键帧催促 → 重建 agent → 指数退避（2s→60s，最多 5 次）→ 2 分钟冷却 | §6.1 自动恢复、§8 看护 |
| `webservice/session.go`（新增，10 KB） | 15:01 | 每设备媒体管线快照（subscribers/codec/rebuild 次数/`IDLE / OK / STALLED / DEAD`）、6s 无帧判 STALLED | §8 连接数、诊断导出 |
| `webservice/apiSystem.go`（新增） | 15:00 | `GET /api/status`、`GET /api/diagnostics` 的返回契约（含日志/系统信息） | §8 诊断导出、日志页面 |
| `webservice/apiFiles.go` / `apiDeviceOps.go`（新增） | 15:00 | 文件传输 / 设备操作类 API | 设备管理增强（原报告未覆盖） |
| `webservice/bootstrap.go`（新增） | 15:00 | 启动引导（与 `main.go` 新的 flag 处理配合） | — |
| `main.go`（修改） | 15:04 | 新 flag：`-version`、`-no-auth`；PIN 为空时**随机生成**而非静默放行 | §4.1 空 PIN、P1-6 部分（仅 Go 侧）、P1-10 |
| `webservice/jwt.go`、`handleUnlock.go`（修改） | 15:04 | 疑似 JWT 密钥随机化 + 解锁限流/并发修复 | P1-10、P1-11 |
| `webservice/webmaster.go`、`webRTCManager.go`、`streamAgent/*`（修改） | 15:00-15:04 | 路由/状态/恢复逻辑重构 | §1.7 间接相关 |

**仍需单独跟踪的空白**（在可预见的改动里没有对应文件）：

1. `app/`（Kotlin）与 `fnpack/`（cmd 脚本）：工作区无改动 → P0-1（升级不停/不拉）、P0-2（pkill 失配）、P1-1/P1-2（Android 15/16 前台服务）、P1-3（UI 轮询）、P1-4（`RootShell` 超时）、P1-5（停止无闭环）、P1-7（日志轮转）、P1-8（`config_callback` 路径）、P1-14（FPK 启动/健康检查）**均仍待修**。
2. FPK 侧 `/healthz` 消费：即使 Go 新增 `/healthz`，`fnpack/cmd/main status` 仍是 PID 判定 → 需要同步改脚本（P1-14/P2-9）。
3. `docker-compose.yml` 的 `PIN=DISABLED`：新 `main.go` 若把"空 PIN"改为随机生成，`DISABLED` 仍会因长度≠6 而 Fatal → P0-3 **仍需修**（且要确认 `-no-auth` 是否成为新的关闭认证方式，compose 应改用它）。
4. 背光恢复（P1-9）、CI（P1-12/P1-13）、Docker 端口（P2/P3-14）：无对应改动。

> 复核建议：待并行改动合并后，重跑本报告的 P0/P1 清单，并特别验证「Android 15/16 自启」「FPK 升级」「背光中断恢复」三条端到端路径。

