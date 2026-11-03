package webservice

// 设备访问层：把「设备解析 + 受控命令执行」从 HTTP handler 里独立出来。
//
// 设计目标：
//  1. 两种部署模式只在这里实现一次：
//     - NAS 模式：webscreen 跑在 NAS 上，通过 `adb -s <serial> shell ...` 驱动设备；
//     - 本机 root 模式（APK 内嵌，utils.IsLocalRootMode()）：服务就跑在被控设备上，
//       直接 exec /system/bin/*（没有 adb，也不需要 adb）。
//  2. 命令全部用 exec.Command 的**参数数组**构造，绝不把用户输入拼进 shell 字符串：
//     - 本机模式：exec.CommandContext(bin, argv[1:]...)，根本不经过 shell；
//     - NAS 模式：adb shell 会把多个参数用空格重新拼成一条远端命令行，因此每个参数
//       都由 shellJoin() 做 POSIX 单引号转义后再交给 adb；用户值只能落在引号内。
//  3. 文件路径先做词法规范化与白名单根校验（validateDevicePath），再在设备上解析
//     符号链接（readlink -f；本机模式用 filepath.EvalSymlinks），解析结果必须仍在
//     白名单根内，从而阻止 `..`、绝对路径逃逸与符号链接逃逸。
//  4. handler 与真机解耦：deviceBackend 是接口，单元测试用 fakeDeviceBackend 替换，
//     不会伪造真机结果（真机行为必须在有设备的环境单独验证）。
//
// 未在无设备环境验证的部分（代码注释中标有「需真机」）：
//   - adb push/pull 的实际传输、adb install 的真实安装；
//   - 各厂商 ROM 上 input/settings/wm/dumpsys 的输出差异（解析器已按实测 Samsung
//     SM-F731U / Android 16 的输出编写，并对缺字段做容错）。

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/gin-gonic/gin"

	"webscreen/sdriver/scrcpy"
	"webscreen/utils"
	"webscreen/webservice/android"
)

const (
	deviceCommandTimeout  = 20 * time.Second
	deviceTransferTimeout = 10 * time.Minute
	deviceInstallTimeout  = 3 * time.Minute
)

// 上传/安装的大小上限。变量而非常量，便于单元测试用很小的阈值验证拒绝逻辑。
var (
	maxUploadFileBytes int64 = 512 << 20 // 单文件 512MB
	// maxUploadBodyBytes 是 multipart 请求体的总上限（比单文件多留一点表单开销）。
	maxUploadBodyBytes int64 = maxUploadFileBytes + 16<<20
	maxAPKFileBytes    int64 = 512 << 20
)

// fileAllowedRoots 是文件管理允许访问的设备目录白名单。
// 只允许用户数据区与临时目录，避免通过文件接口读写系统分区。
// 本机模式下会额外做符号链接解析，解析后仍必须落在这些根之内。
var fileAllowedRoots = []string{
	"/sdcard",
	"/storage/emulated/0",
	"/storage/self/primary",
	"/mnt/sdcard",
	"/data/local/tmp",
	"/data/media/0",
}

// apiError 携带要返回给客户端的 HTTP 状态码，按 doc/api.md 第 7 节约定。
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func apiErrorf(status int, format string, args ...any) *apiError {
	return &apiError{status: status, msg: fmt.Sprintf(format, args...)}
}

// respondDeviceError 把内部错误映射成 {"error":"..."} + 文档约定的状态码。
func respondDeviceError(c *gin.Context, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		c.JSON(ae.status, gin.H{"error": ae.msg})
		return
	}
	// 非预期错误：记录完整信息，响应里只给一行（避免把内部堆栈/长输出直接喷给前端）。
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "internal error"
	}
	log.Printf("[device-ops] %s", msg)
	c.JSON(http.StatusInternalServerError, gin.H{"error": msg})
}

// deviceAccess 是一台已解析且当前可操作的目标设备。
type deviceAccess struct {
	ID     string // 调用方传入的 device_id（用于日志）
	Serial string // adb serial；本机模式为空
	Local  bool   // 是否为本机（APK 内嵌 root）模式
}

func (d *deviceAccess) label() string {
	if d == nil {
		return "<nil>"
	}
	if d.Local {
		return "local(" + d.ID + ")"
	}
	return d.Serial
}

type deviceInfo struct {
	Model          string   `json:"model"`
	AndroidVersion string   `json:"android_version"`
	SDK            int      `json:"sdk"`
	Resolution     string   `json:"resolution"`
	Battery        int      `json:"battery"`
	Charging       bool     `json:"charging"`
	Encoders       []string `json:"encoders"`
}

type fileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
}

type uploadedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// deviceController 是 /api/device/ops 与 /api/files 背后的受控设备后端。
// 生产环境使用 nodeController；单元测试用 fakeDeviceBackend 替换，
// 既不需要真机，也不会把测试变成「伪造真机结果」。
type deviceController interface {
	Resolve(deviceID string) (*deviceAccess, error)
	SendKey(ctx context.Context, dev *deviceAccess, code int) error
	SetRotation(ctx context.Context, dev *deviceAccess, userRotation int) error
	SetVolume(ctx context.Context, dev *deviceAccess, action string, level *int) (int, bool, error)
	Screenshot(ctx context.Context, dev *deviceAccess) ([]byte, error)
	SetScreenState(ctx context.Context, dev *deviceAccess, on bool) error
	Info(ctx context.Context, dev *deviceAccess) (*deviceInfo, error)
	ListDir(ctx context.Context, dev *deviceAccess, dir string) ([]fileEntry, error)
	UploadFiles(ctx context.Context, dev *deviceAccess, dir string, files []*multipart.FileHeader) ([]uploadedFile, error)
	DownloadFile(ctx context.Context, dev *deviceAccess, remotePath string) (name string, size int64, data io.ReadCloser, err error)
	RenamePath(ctx context.Context, dev *deviceAccess, from, to string) error
	DeletePath(ctx context.Context, dev *deviceAccess, target string) error
	InstallAPK(ctx context.Context, dev *deviceAccess, fh *multipart.FileHeader) (pkg string, output string, err error)
}

// nodeController 是生产环境的 deviceController 实现：直接驱动 adb / 本机命令。
// 它没有可变状态，所有请求都通过参数传递，天然并发安全。
type nodeController struct{}

// deviceBackend 是全局后端；测试替换后必须恢复（见 apiDeviceOps_test.go）。
var deviceBackend deviceController = &nodeController{}

// resolveDeviceParam 是 handler 的统一入口：任何接口都必须先通过它校验设备存在。
func resolveDeviceParam(c *gin.Context, deviceID string) (*deviceAccess, bool) {
	dev, err := deviceBackend.Resolve(strings.TrimSpace(deviceID))
	if err != nil {
		respondDeviceError(c, err)
		return nil, false
	}
	return dev, true
}

// ---------------------------------------------------------------------------
// 设备解析
// ---------------------------------------------------------------------------

// Resolve 把前端传来的 device_id 解析成一台当前可用的设备。
//
//   - 本机 root 模式：服务就在唯一那台设备上，任何非空 device_id 都属于本机
//     （前端可能传 "local"，也可能传 scrcpy 的本地设备名），不存在「找不到」。
//   - NAS 模式：以 `adb devices` 的在线列表为权威，严格匹配 serial；
//     不采用「只有一台在线就随便用」的兜底，避免误操作到别的设备。
func (n *nodeController) Resolve(deviceID string) (*deviceAccess, error) {
	id := strings.TrimSpace(deviceID)
	if id == "" {
		return nil, apiErrorf(http.StatusBadRequest, "device_id is required")
	}
	if utils.IsLocalRootMode() {
		return &deviceAccess{ID: id, Local: true}, nil
	}
	adbPath, err := utils.GetADBPath()
	if err != nil {
		return nil, apiErrorf(http.StatusInternalServerError, "adb is not available: %v", err)
	}
	online := listADBSerials(adbPath)
	if len(online) == 0 {
		return nil, apiErrorf(http.StatusNotFound, "no android device is connected or authorised")
	}
	if serial, ok := matchADBSerial(id, online); ok {
		return &deviceAccess{ID: id, Serial: serial}, nil
	}
	// 注册表里有、但当前不在线：给出更明确的 404，而不是让请求走到 adb 再报错。
	for _, d := range android.GetManager().Snapshot() {
		if d.Serial == id || d.DisplayName() == id || d.HardwareID == id {
			return nil, apiErrorf(http.StatusNotFound, "device %q is registered but not online", id)
		}
	}
	return nil, apiErrorf(http.StatusNotFound, "device %q was not found", id)
}

// adbSerialSuffixRe 匹配 scrcpy 设备标识里的 `_<usbIndex>` / `_<usbIndex>_<transportId>`
// 后缀，例如 10fda345_0_0、10fda345_0。
var adbSerialSuffixRe = regexp.MustCompile(`_\d{1,3}(_\d{1,3})?$`)

// adbSerialCandidates 列出 device_id 可能对应的 adb 串号形态。
//
// 串流页面 URL 里的设备标识并不统一：实测出现过 `10fda345`、`10fda345_0_0`
// （scrcpy 三段式）与 `android_10fda345`（<deviceType>_<serial>）。这里穷举
// 有限的几种变形，而不是"包含关系"模糊匹配。
func adbSerialCandidates(id string) []string {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	out := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(id)
	if strings.HasPrefix(id, "android_") {
		add(strings.TrimPrefix(id, "android_"))
	}
	if loc := adbSerialSuffixRe.FindStringIndex(id); loc != nil && loc[0] > 0 {
		trimmed := id[:loc[0]]
		add(trimmed)
		if strings.HasPrefix(trimmed, "android_") {
			add(strings.TrimPrefix(trimmed, "android_"))
		}
	}
	return out
}

// matchADBSerial 在在线串号里精确匹配候选形态。
func matchADBSerial(id string, online []string) (string, bool) {
	candidates := adbSerialCandidates(id)
	for _, c := range candidates {
		for _, s := range online {
			if s == c {
				return s, true
			}
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// 受控命令执行（双模式）
// ---------------------------------------------------------------------------

// localBinaryPaths 把命令名映射到 Android 上的绝对路径。
// 本机模式直接用 exec 参数数组执行，不经过 shell；路径固定可避免依赖 PATH。
var localBinaryPaths = map[string]string{
	"input":     "/system/bin/input",
	"settings":  "/system/bin/settings",
	"getprop":   "/system/bin/getprop",
	"screencap": "/system/bin/screencap",
	"pm":        "/system/bin/pm",
	"wm":        "/system/bin/wm",
	"ls":        "/system/bin/ls",
	"rm":        "/system/bin/rm",
	"mv":        "/system/bin/mv",
	"mkdir":     "/system/bin/mkdir",
	"readlink":  "/system/bin/readlink",
	"dumpsys":   "/system/bin/dumpsys",
	"stat":      "/system/bin/stat",
	"cat":       "/system/bin/cat",
	"cmd":       "/system/bin/cmd",
	"test":      "/system/bin/test",
}

func localBinary(name string) string {
	if p, ok := localBinaryPaths[name]; ok {
		return p
	}
	return name
}

// remoteQuote 用 POSIX 单引号把任意参数转义成一个字面量。
// 这是 NAS 模式的关键安全边界：adb shell 会把参数用空格拼成远端命令行，
// 不转义时 path 里的 `;`、`$()`、空格都会被远端 shell 解释。
func remoteQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellJoin 把参数数组变成一条远端 shell 命令行，每个参数都被单引号包裹。
func shellJoin(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = remoteQuote(a)
	}
	return strings.Join(quoted, " ")
}

// runCommand 在设备上执行 argv，返回 stdout。
// 注意：argv 里的用户值不会进入本机 shell；NAS 模式经 shellJoin 转义后由 adb
// 交给设备 shell，参数始终是字面量（不是拼接出来的命令片段）。
func (n *nodeController) runCommand(ctx context.Context, dev *deviceAccess, argv ...string) (string, error) {
	return n.runCommandTimeout(ctx, dev, deviceCommandTimeout, argv...)
}

func (n *nodeController) runCommandTimeout(ctx context.Context, dev *deviceAccess, timeout time.Duration, argv ...string) (string, error) {
	if dev == nil {
		return "", errors.New("device is no longer available")
	}
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if dev.Local {
		cmd = exec.CommandContext(ctx, localBinary(argv[0]), argv[1:]...)
	} else {
		adbPath, err := utils.GetADBPath()
		if err != nil {
			return "", err
		}
		cmd = exec.CommandContext(ctx, adbPath, "-s", dev.Serial, "shell", shellJoin(argv))
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := stdout.String()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(out)
		}
		return out, fmt.Errorf("%s: %w (%s)", strings.Join(argv, " "), err, msg)
	}
	return out, nil
}

// runQuiet 执行命令并忽略错误（用于探测性读取，例如 getprop）。
func (n *nodeController) runQuiet(ctx context.Context, dev *deviceAccess, argv ...string) string {
	out, _ := n.runCommand(ctx, dev, argv...)
	return out
}

// errFromCommand 把设备命令失败映射成文档约定的状态码。
func errFromCommand(err error, action string) error {
	if err == nil {
		return nil
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no such file") || strings.Contains(low, "does not exist"):
		return apiErrorf(http.StatusNotFound, "%s: not found on device", action)
	case strings.Contains(low, "permission denied"):
		return apiErrorf(http.StatusForbidden, "%s: permission denied on device", action)
	case strings.Contains(low, "device offline") || strings.Contains(low, "device not found") ||
		strings.Contains(low, "no devices/emulators found") || strings.Contains(low, "device unauthorized"):
		return apiErrorf(http.StatusNotFound, "%s: device is not available", action)
	}
	return fmt.Errorf("%s: %w", action, err)
}

// ---------------------------------------------------------------------------
// 路径校验
// ---------------------------------------------------------------------------

// hasDotDotSegment 检查路径中是否存在 `..` 段（即使 Clean 后仍在根内也一律拒绝）。
func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func withinAllowedRoot(clean string) bool {
	for _, root := range fileAllowedRoots {
		if clean == root || strings.HasPrefix(clean, root+"/") {
			return true
		}
	}
	return false
}

// validateDevicePath 做词法级规范化 + 白名单根校验。
// 返回 400 表示参数本身非法，403 表示越界/路径穿越被拒绝。
func validateDevicePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", apiErrorf(http.StatusBadRequest, "path is required")
	}
	if !strings.HasPrefix(p, "/") {
		return "", apiErrorf(http.StatusBadRequest, "path must be an absolute device path")
	}
	if strings.ContainsRune(p, 0) {
		return "", apiErrorf(http.StatusBadRequest, "path contains a NUL byte")
	}
	if hasDotDotSegment(p) {
		return "", apiErrorf(http.StatusForbidden, "path traversal ('..') is not allowed")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", apiErrorf(http.StatusBadRequest, "path contains control characters")
		}
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", apiErrorf(http.StatusForbidden, "path %q is outside the allowed roots", clean)
	}
	if !withinAllowedRoot(clean) {
		return "", apiErrorf(http.StatusForbidden, "path %q is outside the allowed roots (%s)",
			clean, strings.Join(fileAllowedRoots, ", "))
	}
	return clean, nil
}

// sanitizeUploadFileName 去掉客户端文件名里的路径分隔符，只保留安全的基名。
func sanitizeUploadFileName(raw string) (string, error) {
	name := raw
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "", apiErrorf(http.StatusBadRequest, "invalid file name %q", raw)
	}
	if strings.ContainsAny(name, "\x00\n\r") {
		return "", apiErrorf(http.StatusBadRequest, "file name contains control characters")
	}
	if len(name) > 255 {
		return "", apiErrorf(http.StatusBadRequest, "file name is too long")
	}
	return name, nil
}

// resolveLocalPathSymlinks 解析本机模式下路径中的符号链接。
// 逐级向上找到第一个存在的祖先做 EvalSymlinks，再拼回不存在的尾部，
// 这样「目标不存在」的创建类操作也能拿到真实的父目录。
func resolveLocalPathSymlinks(p string) string {
	cur := p
	var suffix []string
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				real = filepath.Join(real, suffix[i])
			}
			return real
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == "." {
			return p
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

// resolvePath 在设备上解析符号链接，并要求解析结果仍在白名单根内。
//   - 本机模式：filepath.EvalSymlinks（真实文件系统，可直接判定符号链接逃逸）；
//   - NAS 模式：`readlink -f`（Android toybox 对不存在的路径也会输出规范化结果）。
func (n *nodeController) resolvePath(ctx context.Context, dev *deviceAccess, p string) (string, error) {
	realPath := p
	if dev.Local {
		realPath = resolveLocalPathSymlinks(p)
	} else {
		if out, err := n.runCommand(ctx, dev, "readlink", "-f", "--", p); err == nil {
			if v := strings.TrimSpace(out); v != "" {
				realPath = v
			}
		}
	}
	if _, err := validateDevicePath(realPath); err != nil {
		return "", apiErrorf(http.StatusForbidden,
			"path %q resolves outside the allowed roots (%s)", p, realPath)
	}
	return realPath, nil
}

// resolveParentPath 只解析目标路径的父目录，用于「目标可能不存在」的创建/重命名场景。
func (n *nodeController) resolveParentPath(ctx context.Context, dev *deviceAccess, p string) (string, error) {
	parent, base := path.Dir(p), path.Base(p)
	realParent, err := n.resolvePath(ctx, dev, parent)
	if err != nil {
		return "", err
	}
	return path.Join(realParent, base), nil
}

// statIsDir 返回（是否存在, 是否目录）。不存在的路径不视为错误。
func (n *nodeController) statIsDir(ctx context.Context, dev *deviceAccess, p string) (bool, bool, error) {
	if dev.Local {
		st, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return false, false, nil
			}
			if os.IsPermission(err) {
				return true, false, apiErrorf(http.StatusForbidden, "permission denied: %s", p)
			}
			return false, false, err
		}
		return true, st.IsDir(), nil
	}
	out, err := n.runCommand(ctx, dev, "ls", "-ld", "--", p)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "no such file") || strings.Contains(low, "not found") {
			return false, false, nil
		}
		if strings.Contains(low, "permission denied") {
			return true, false, apiErrorf(http.StatusForbidden, "permission denied: %s", p)
		}
		return false, false, err
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) == 0 || fields[0] == "" {
		return false, false, nil
	}
	return true, fields[0][0] == 'd', nil
}

// ---------------------------------------------------------------------------
// 设备操作实现
// ---------------------------------------------------------------------------

func (n *nodeController) SendKey(ctx context.Context, dev *deviceAccess, code int) error {
	_, err := n.runCommand(ctx, dev, "input", "keyevent", strconv.Itoa(code))
	if err != nil {
		return errFromCommand(err, "send key")
	}
	return nil
}

// SetRotation 关闭自动旋转并写入 user_rotation（0=0°, 1=90°, 3=270°）。
func (n *nodeController) SetRotation(ctx context.Context, dev *deviceAccess, userRotation int) error {
	if _, err := n.runCommand(ctx, dev, "settings", "put", "system", "accelerometer_rotation", "0"); err != nil {
		return errFromCommand(err, "disable auto rotation")
	}
	if _, err := n.runCommand(ctx, dev, "settings", "put", "system", "user_rotation", strconv.Itoa(userRotation)); err != nil {
		return errFromCommand(err, "set rotation")
	}
	return nil
}

type audioVolumeState struct {
	Index int
	Min   int
	Max   int
	Muted bool
	Found bool
}

// volumePercent 把 Android 的音量索引换算成文档里的 0-100。
func volumePercent(index, max int) int {
	if max <= 0 {
		return 0
	}
	if index < 0 {
		index = 0
	}
	if index > max {
		index = max
	}
	return (index*100 + max/2) / max
}

func (n *nodeController) readVolumeState(ctx context.Context, dev *deviceAccess) (audioVolumeState, error) {
	out, err := n.runCommand(ctx, dev, "dumpsys", "audio")
	if err != nil {
		return audioVolumeState{}, errFromCommand(err, "read volume")
	}
	st := parseAudioVolumeDump(out)
	if !st.Found {
		return audioVolumeState{}, apiErrorf(http.StatusInternalServerError,
			"could not parse STREAM_MUSIC volume from dumpsys audio")
	}
	return st, nil
}

func (n *nodeController) SetVolume(ctx context.Context, dev *deviceAccess, action string, level *int) (int, bool, error) {
	before, err := n.readVolumeState(ctx, dev)
	if err != nil {
		return 0, false, err
	}
	switch action {
	case "up", "down":
		key := "24"
		if action == "down" {
			key = "25"
		}
		if _, err := n.runCommand(ctx, dev, "input", "keyevent", key); err != nil {
			return 0, false, errFromCommand(err, "volume "+action)
		}
	case "mute", "unmute":
		// KEYCODE_VOLUME_MUTE(164) 是切换语义：已是目标状态时不做任何事。
		if before.Muted != (action == "mute") {
			if _, err := n.runCommand(ctx, dev, "input", "keyevent", "164"); err != nil {
				return 0, false, errFromCommand(err, "volume "+action)
			}
		}
	case "set":
		if level == nil {
			return 0, false, apiErrorf(http.StatusBadRequest, "level is required when action=set")
		}
		lo, hi := before.Min, before.Max
		if hi <= lo {
			hi = lo + 1
		}
		idx := lo + int((int64(*level)*(int64(hi-lo))+50)/100)
		if idx < lo {
			idx = lo
		}
		if idx > hi {
			idx = hi
		}
		// cmd media_session 的 --set 接收的是索引（不是百分比）。
		if _, err := n.runCommand(ctx, dev, "cmd", "media_session", "volume",
			"--stream", "3", "--set", strconv.Itoa(idx)); err != nil {
			return 0, false, errFromCommand(err, "set volume")
		}
	default:
		return 0, false, apiErrorf(http.StatusBadRequest, "unsupported volume action %q", action)
	}
	// AudioService 异步落盘，给一个很短的稳定窗口再读回真实状态。
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
	}
	after, err := n.readVolumeState(ctx, dev)
	if err != nil {
		return 0, false, err
	}
	return volumePercent(after.Index, after.Max), after.Muted, nil
}

// pngSignature 用于从 screencap 输出里定位 PNG 起始位置。
var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// stripScreencapPNG 去掉 screencap 打在 stdout 的告警文本。
// 实测 Samsung SM-F731U（Android 16，多屏/DeX）会在 PNG 前输出
// "[Warning] Multiple displays were found..."，直接当 PNG 返回会让 <img> 显示裂图。
func stripScreencapPNG(data []byte) ([]byte, error) {
	if i := bytes.Index(data, pngSignature); i >= 0 {
		return data[i:], nil
	}
	snippet := data
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	return nil, fmt.Errorf("screencap did not produce a PNG: %q", strings.TrimSpace(string(snippet)))
}

func (n *nodeController) Screenshot(ctx context.Context, dev *deviceAccess) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if dev.Local {
		// 本机模式：screencap 直接输出 PNG 到 stdout（不落临时文件，避免清理问题）。
		cmd = exec.CommandContext(ctx, localBinary("screencap"), "-p")
	} else {
		adbPath, err := utils.GetADBPath()
		if err != nil {
			return nil, err
		}
		// exec-out 保持二进制原样，不做 \n -> \r\n 转换（adb shell 会做 tty 转换）。
		cmd = exec.CommandContext(ctx, adbPath, "-s", dev.Serial, "exec-out", "screencap", "-p")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errFromCommand(fmt.Errorf("screencap: %w (%s)", err, strings.TrimSpace(stderr.String())), "screenshot")
	}
	return stripScreencapPNG(stdout.Bytes())
}

func (n *nodeController) SetScreenState(ctx context.Context, dev *deviceAccess, on bool) error {
	key := "224" // KEYCODE_WAKEUP
	if !on {
		key = "223" // KEYCODE_SLEEP
	}
	if _, err := n.runCommand(ctx, dev, "input", "keyevent", key); err != nil {
		return errFromCommand(err, "set screen state")
	}
	if on {
		// 尽力而为：部分 ROM 没有 wm dismiss-keyguard，失败不影响亮屏结果。
		n.runQuiet(ctx, dev, "wm", "dismiss-keyguard")
	}
	return nil
}

func (n *nodeController) Info(ctx context.Context, dev *deviceAccess) (*deviceInfo, error) {
	info := &deviceInfo{Encoders: []string{}}
	info.Model = strings.TrimSpace(n.runQuiet(ctx, dev, "getprop", "ro.product.model"))
	if info.Model == "" {
		info.Model = strings.TrimSpace(n.runQuiet(ctx, dev, "getprop", "ro.product.name"))
	}
	info.AndroidVersion = strings.TrimSpace(n.runQuiet(ctx, dev, "getprop", "ro.build.version.release"))
	info.SDK, _ = strconv.Atoi(strings.TrimSpace(n.runQuiet(ctx, dev, "getprop", "ro.build.version.sdk")))
	info.Resolution = parseWMsize(n.runQuiet(ctx, dev, "wm", "size"))
	info.Battery, info.Charging = parseBatteryDump(n.runQuiet(ctx, dev, "dumpsys", "battery"))
	info.Encoders = n.videoEncoders(ctx, dev)
	if info.Model == "" && info.AndroidVersion == "" && info.SDK == 0 {
		return nil, apiErrorf(http.StatusInternalServerError,
			"device did not answer getprop; it may be unauthorised or offline")
	}
	return info, nil
}

// videoEncoders 复用 sdriver/scrcpy 已有的枚举逻辑（读设备上的 media_codecs*.xml），
// 避免再维护一份 shell 命令；本机模式读本地文件，NAS 模式经 adb 读取。
func (n *nodeController) videoEncoders(ctx context.Context, dev *deviceAccess) []string {
	if dev.Local {
		return scrcpy.LocalVideoEncoderList()
	}
	ctx, cancel := context.WithTimeout(ctx, deviceCommandTimeout)
	defer cancel()
	client := scrcpy.NewADBClient(dev.Serial, "", ctx)
	defer client.Stop()
	out := client.SupportedVideoEncoderList()
	if out == nil {
		return []string{}
	}
	return out
}

func (n *nodeController) ListDir(ctx context.Context, dev *deviceAccess, dir string) ([]fileEntry, error) {
	realDir, err := n.resolvePath(ctx, dev, dir)
	if err != nil {
		return nil, err
	}
	exists, isDir, err := n.statIsDir(ctx, dev, realDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, apiErrorf(http.StatusNotFound, "directory %q does not exist on the device", dir)
	}
	if !isDir {
		return nil, apiErrorf(http.StatusBadRequest, "%q is not a directory", dir)
	}
	ctx, cancel := context.WithTimeout(ctx, deviceCommandTimeout)
	defer cancel()
	out, err := n.runCommand(ctx, dev, "ls", "-lan", "--", realDir)
	if err != nil {
		return nil, errFromCommand(err, "list directory")
	}
	// 条目路径用调用方传入的 clean 路径拼接（/sdcard/...），后续请求会再次解析符号链接。
	return parseLsLong(out, dir), nil
}

func (n *nodeController) UploadFiles(ctx context.Context, dev *deviceAccess, dir string, files []*multipart.FileHeader) ([]uploadedFile, error) {
	realDir, err := n.resolvePath(ctx, dev, dir)
	if err != nil {
		return nil, err
	}
	exists, isDir, err := n.statIsDir(ctx, dev, realDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, apiErrorf(http.StatusNotFound, "target directory %q does not exist on the device", dir)
	}
	if !isDir {
		return nil, apiErrorf(http.StatusBadRequest, "target path %q is not a directory", dir)
	}
	if len(files) == 0 {
		return nil, apiErrorf(http.StatusBadRequest, `multipart field "file" is required`)
	}

	var adbPath string
	if !dev.Local {
		adbPath, err = utils.GetADBPath()
		if err != nil {
			return nil, err
		}
	}

	uploaded := make([]uploadedFile, 0, len(files))
	for _, fh := range files {
		if fh == nil {
			continue
		}
		name, err := validateUploadFile(fh)
		if err != nil {
			return uploaded, err
		}
		remotePath := path.Join(realDir, name)
		if _, err := validateDevicePath(remotePath); err != nil {
			return uploaded, err
		}

		if dev.Local {
			size, err := writeMultipartFile(fh, remotePath, 0o644)
			if err != nil {
				return uploaded, err
			}
			uploaded = append(uploaded, uploadedFile{Name: name, Size: size})
			continue
		}

		// NAS 模式：先落到本机临时文件，再 adb push（sync 协议，路径不经 shell）。
		tmp, err := os.CreateTemp("", "webscreen-upload-*")
		if err != nil {
			return uploaded, err
		}
		tmpPath := tmp.Name()
		tmp.Close()
		size, err := writeMultipartFile(fh, tmpPath, 0o600)
		if err != nil {
			os.Remove(tmpPath)
			return uploaded, err
		}
		pushCtx, cancel := context.WithTimeout(ctx, deviceTransferTimeout)
		cmd := exec.CommandContext(pushCtx, adbPath, "-s", dev.Serial, "push", tmpPath, remotePath)
		out, pushErr := cmd.CombinedOutput()
		cancel()
		os.Remove(tmpPath)
		if pushErr != nil {
			return uploaded, errFromCommand(
				fmt.Errorf("adb push: %w (%s)", pushErr, strings.TrimSpace(string(out))), "upload "+name)
		}
		uploaded = append(uploaded, uploadedFile{Name: name, Size: size})
	}
	return uploaded, nil
}

// validateUploadFile 校验一个上传文件：文件名只能保留基名，且不超过单文件上限。
// handler 与后端各调用一次（后端不信任 handler）。
func validateUploadFile(fh *multipart.FileHeader) (string, error) {
	if fh == nil {
		return "", apiErrorf(http.StatusBadRequest, `multipart field "file" is required`)
	}
	name, err := sanitizeUploadFileName(fh.Filename)
	if err != nil {
		return "", err
	}
	if fh.Size > maxUploadFileBytes {
		return "", apiErrorf(http.StatusBadRequest,
			"file %q is too large (%d bytes; limit %d)", name, fh.Size, maxUploadFileBytes)
	}
	return name, nil
}

// validateAPKFile 校验安装包：必须是 .apk 且不超过大小上限。
func validateAPKFile(fh *multipart.FileHeader) (string, error) {
	if fh == nil {
		return "", apiErrorf(http.StatusBadRequest, `multipart field "file" is required`)
	}
	name, err := sanitizeUploadFileName(fh.Filename)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(strings.ToLower(name), ".apk") {
		return "", apiErrorf(http.StatusBadRequest, "file %q is not an .apk", name)
	}
	if fh.Size > maxAPKFileBytes {
		return "", apiErrorf(http.StatusBadRequest,
			"apk %q is too large (%d bytes; limit %d)", name, fh.Size, maxAPKFileBytes)
	}
	return name, nil
}

// writeMultipartFile 把 multipart 文件写成本机文件，并强制单文件大小上限。
func writeMultipartFile(fh *multipart.FileHeader, dest string, mode os.FileMode) (int64, error) {
	src, err := fh.Open()
	if err != nil {
		return 0, err
	}
	defer src.Close()
	dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, maxUploadFileBytes+1))
	closeErr := dst.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	if n > maxUploadFileBytes {
		return n, apiErrorf(http.StatusBadRequest,
			"file %q is too large (limit %d bytes)", fh.Filename, maxUploadFileBytes)
	}
	return n, nil
}

func (n *nodeController) DownloadFile(ctx context.Context, dev *deviceAccess, remotePath string) (string, int64, io.ReadCloser, error) {
	realPath, err := n.resolvePath(ctx, dev, remotePath)
	if err != nil {
		return "", 0, nil, err
	}
	exists, isDir, err := n.statIsDir(ctx, dev, realPath)
	if err != nil {
		return "", 0, nil, err
	}
	if !exists {
		return "", 0, nil, apiErrorf(http.StatusNotFound, "file %q does not exist on the device", remotePath)
	}
	if isDir {
		return "", 0, nil, apiErrorf(http.StatusBadRequest, "cannot download directory %q", remotePath)
	}
	name := path.Base(remotePath)
	if name == "" || name == "." || name == "/" {
		return "", 0, nil, apiErrorf(http.StatusBadRequest, "invalid download path %q", remotePath)
	}

	if dev.Local {
		f, err := os.Open(realPath)
		if err != nil {
			if os.IsNotExist(err) {
				return "", 0, nil, apiErrorf(http.StatusNotFound, "file %q does not exist on the device", remotePath)
			}
			if os.IsPermission(err) {
				return "", 0, nil, apiErrorf(http.StatusForbidden, "permission denied: %s", remotePath)
			}
			return "", 0, nil, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return "", 0, nil, err
		}
		return name, st.Size(), f, nil
	}

	adbPath, err := utils.GetADBPath()
	if err != nil {
		return "", 0, nil, err
	}
	tmp, err := os.CreateTemp("", "webscreen-download-*")
	if err != nil {
		return "", 0, nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	pullCtx, cancel := context.WithTimeout(ctx, deviceTransferTimeout)
	cmd := exec.CommandContext(pullCtx, adbPath, "-s", dev.Serial, "pull", realPath, tmpPath)
	out, pullErr := cmd.CombinedOutput()
	cancel()
	if pullErr != nil {
		os.Remove(tmpPath)
		return "", 0, nil, errFromCommand(
			fmt.Errorf("adb pull: %w (%s)", pullErr, strings.TrimSpace(string(out))), "download")
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		return "", 0, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		os.Remove(tmpPath)
		return "", 0, nil, err
	}
	return name, st.Size(), &tempFileReader{File: f, path: tmpPath}, nil
}

// tempFileReader 在 Close 时删除 adb pull 产生的临时文件。
type tempFileReader struct {
	*os.File
	path string
}

func (t *tempFileReader) Close() error {
	err := t.File.Close()
	_ = os.Remove(t.path)
	return err
}

func (n *nodeController) RenamePath(ctx context.Context, dev *deviceAccess, from, to string) error {
	realFrom, err := n.resolvePath(ctx, dev, from)
	if err != nil {
		return err
	}
	exists, _, err := n.statIsDir(ctx, dev, realFrom)
	if err != nil {
		return err
	}
	if !exists {
		return apiErrorf(http.StatusNotFound, "%q does not exist on the device", from)
	}
	// 目标只解析父目录（目标本身可能不存在；父目录若是逃逸的符号链接必须拒绝）。
	realTo, err := n.resolveParentPath(ctx, dev, to)
	if err != nil {
		return err
	}
	if realFrom == realTo {
		return nil
	}
	if _, err := n.runCommand(ctx, dev, "mv", "-f", realFrom, realTo); err != nil {
		return errFromCommand(err, "rename")
	}
	return nil
}

func (n *nodeController) DeletePath(ctx context.Context, dev *deviceAccess, target string) error {
	realPath, err := n.resolvePath(ctx, dev, target)
	if err != nil {
		return err
	}
	exists, _, err := n.statIsDir(ctx, dev, realPath)
	if err != nil {
		return err
	}
	if !exists {
		return apiErrorf(http.StatusNotFound, "%q does not exist on the device", target)
	}
	for _, root := range fileAllowedRoots {
		if realPath == root {
			return apiErrorf(http.StatusForbidden, "refusing to delete the allowed root %q", root)
		}
	}
	if _, err := n.runCommand(ctx, dev, "rm", "-r", realPath); err != nil {
		return errFromCommand(err, "delete")
	}
	return nil
}

func (n *nodeController) InstallAPK(ctx context.Context, dev *deviceAccess, fh *multipart.FileHeader) (string, string, error) {
	if fh == nil {
		return "", "", apiErrorf(http.StatusBadRequest, `multipart field "file" is required`)
	}
	if _, err := validateAPKFile(fh); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp("", "webscreen-install-*.apk")
	if err != nil {
		return "", "", err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if _, err := writeMultipartFile(fh, tmpPath, 0o600); err != nil {
		return "", "", err
	}
	// 包名从 APK 的 AndroidManifest.xml 里读，失败不影响安装，只是响应里 package 为空。
	pkg, _ := readAPKPackageName(tmpPath)

	var output string
	if dev.Local {
		// 本机 root 模式：pm install -r <tmp>（直接 exec，不经 shell）。
		output, err = n.runCommandTimeout(ctx, dev, deviceInstallTimeout, "pm", "install", "-r", tmpPath)
	} else {
		adbPath, adbErr := utils.GetADBPath()
		if adbErr != nil {
			return pkg, "", adbErr
		}
		installCtx, cancel := context.WithTimeout(ctx, deviceInstallTimeout)
		cmd := exec.CommandContext(installCtx, adbPath, "-s", dev.Serial, "install", "-r", tmpPath)
		out, installErr := cmd.CombinedOutput()
		cancel()
		output = string(out)
		err = installErr
	}
	trimmed := strings.TrimSpace(output)
	if err != nil || !strings.Contains(trimmed, "Success") {
		return pkg, trimmed, errFromCommand(
			fmt.Errorf("install apk: %w (%s)", err, trimmed), "install apk")
	}
	return pkg, trimmed, nil
}

// ---------------------------------------------------------------------------
// 输出解析（纯函数，便于无设备单元测试）
// ---------------------------------------------------------------------------

// parseLsLong 解析 Android toybox `ls -lan -- <dir>` 的长格式输出。
//
// 实测格式（Samsung SM-F731U / Android 16）：
//
//	total 3737
//	drwxrws---  2 10307 1023   3452 2025-11-10 14:08 Alarms
//	-rw-rw----  1 10307 1023     32 2026-07-28 13:07 a file with spaces.txt
//	lrwxrwxrwx  1     0    0     21 2022-01-01 08:00 sdcard -> /storage/self/primary
//
// 字段：mode links uid gid size date time name...；mode 可能带 SELinux 后缀 "."。
func parseLsLong(out, dir string) []fileEntry {
	entries := make([]fileEntry, 0, 32)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "total ") || strings.HasPrefix(trimmed, "ls:") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 8 {
			continue
		}
		mode := fields[0]
		if mode == "" || !strings.ContainsRune("-dlbcsp", rune(mode[0])) {
			continue
		}
		size, err := strconv.ParseInt(fields[4], 10, 64)
		if err != nil {
			continue
		}
		name := strings.Join(fields[7:], " ")
		if mode[0] == 'l' {
			if i := strings.Index(name, " -> "); i >= 0 {
				name = name[:i]
			}
		}
		name = strings.TrimSpace(name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		entries = append(entries, fileEntry{
			Name:  name,
			Path:  path.Join(dir, name),
			Dir:   mode[0] == 'd',
			Size:  size,
			Mtime: parseLsTime(fields[5], fields[6]),
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries
}

func parseLsTime(date, clock string) string {
	if t, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, time.Local); err == nil {
		return t.Format(time.RFC3339)
	}
	return strings.TrimSpace(date + " " + clock)
}

var wmSizeRe = regexp.MustCompile(`(?m)^\s*(Override|Physical) size:\s*([0-9]+)x([0-9]+)`)

// parseWMsize 解析 `wm size`，优先返回 Override size（实际生效的分辨率）。
func parseWMsize(out string) string {
	best := ""
	for _, m := range wmSizeRe.FindAllStringSubmatch(out, -1) {
		best = m[2] + "x" + m[3]
		if m[1] == "Override" {
			return best
		}
	}
	return best
}

// parseBatteryDump 解析 `dumpsys battery` 的 level/status/powered 字段。
func parseBatteryDump(out string) (int, bool) {
	level := 0
	charging := false
	for _, raw := range strings.Split(out, "\n") {
		t := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(t, "level:"):
			level, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "level:")))
		case strings.HasPrefix(t, "status:"):
			status, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "status:")))
			// 2 = BATTERY_STATUS_CHARGING, 5 = BATTERY_STATUS_FULL
			if status == 2 || status == 5 {
				charging = true
			}
		case strings.HasPrefix(t, "AC powered:"), strings.HasPrefix(t, "USB powered:"),
			strings.HasPrefix(t, "Wireless powered:"):
			if strings.HasSuffix(strings.TrimSpace(t), "true") {
				charging = true
			}
		}
	}
	return level, charging
}

// parseAudioVolumeDump 解析 `dumpsys audio` 中 STREAM_MUSIC 的区块。
func parseAudioVolumeDump(out string) audioVolumeState {
	var st audioVolumeState
	inMusic := false
	for _, raw := range strings.Split(out, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "- STREAM_") || (strings.HasPrefix(t, "STREAM_") && strings.HasSuffix(t, ":")) {
			inMusic = strings.HasPrefix(t, "- STREAM_MUSIC") || strings.HasPrefix(t, "STREAM_MUSIC:")
			if inMusic {
				st.Found = true
			}
			continue
		}
		if !inMusic {
			continue
		}
		switch {
		case strings.HasPrefix(t, "Muted:"):
			st.Muted = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(t, "Muted:")), "true")
		case strings.HasPrefix(t, "Min:"):
			st.Min, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "Min:")))
		case strings.HasPrefix(t, "Max:"):
			st.Max, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "Max:")))
		case strings.HasPrefix(t, "streamVolume:"):
			st.Index, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(t, "streamVolume:")))
		}
	}
	return st
}

// ---------------------------------------------------------------------------
// APK 包名解析（AndroidManifest.xml 是 Android 二进制 XML）
// ---------------------------------------------------------------------------

const (
	axmlChunkStringPool   = 0x0001
	axmlChunkStartElement = 0x0102
	axmlTypeString        = 0x03
)

type axmlStringPool struct {
	data         []byte
	offsets      []uint32
	utf8         bool
	stringsStart int
}

func parseAXMLStringPool(chunk []byte) (*axmlStringPool, error) {
	if len(chunk) < 28 {
		return nil, errors.New("string pool chunk too short")
	}
	headerSize := int(binary.LittleEndian.Uint16(chunk[2:4]))
	stringCount := int(binary.LittleEndian.Uint32(chunk[8:12]))
	flags := binary.LittleEndian.Uint32(chunk[16:20])
	stringsStart := int(binary.LittleEndian.Uint32(chunk[20:24]))
	if headerSize < 28 || headerSize > len(chunk) {
		return nil, errors.New("bad string pool header")
	}
	offsetsEnd := headerSize + stringCount*4
	if stringCount < 0 || offsetsEnd > len(chunk) {
		return nil, errors.New("bad string pool offset table")
	}
	offsets := make([]uint32, stringCount)
	for i := 0; i < stringCount; i++ {
		offsets[i] = binary.LittleEndian.Uint32(chunk[headerSize+i*4 : headerSize+i*4+4])
	}
	return &axmlStringPool{
		data:         chunk,
		offsets:      offsets,
		utf8:         flags&0x100 != 0,
		stringsStart: stringsStart,
	}, nil
}

func decodeAXMLLength8(b []byte) (int, int) {
	if len(b) == 0 {
		return 0, 0
	}
	if b[0]&0x80 == 0 {
		return int(b[0]), 1
	}
	if len(b) < 2 {
		return 0, 1
	}
	return int(b[0]&0x7f)<<8 | int(b[1]), 2
}

func (p *axmlStringPool) str(idx uint32) string {
	if p == nil || idx == 0xFFFFFFFF || int(idx) >= len(p.offsets) {
		return ""
	}
	off := p.stringsStart + int(p.offsets[idx])
	if off < 0 || off >= len(p.data) {
		return ""
	}
	b := p.data[off:]
	if p.utf8 {
		if _, n := decodeAXMLLength8(b); n > 0 {
			b = b[n:]
		} else {
			return ""
		}
		byteLen, n := decodeAXMLLength8(b)
		if n <= 0 {
			return ""
		}
		b = b[n:]
		if byteLen > len(b) {
			byteLen = len(b)
		}
		return string(b[:byteLen])
	}
	if len(b) < 2 {
		return ""
	}
	units := int(binary.LittleEndian.Uint16(b))
	b = b[2:]
	if units&0x8000 != 0 {
		if len(b) < 2 {
			return ""
		}
		units = ((units & 0x7fff) << 16) | int(binary.LittleEndian.Uint16(b))
		b = b[2:]
	}
	if units*2 > len(b) {
		units = len(b) / 2
	}
	runes := make([]uint16, units)
	for i := 0; i < units; i++ {
		runes[i] = binary.LittleEndian.Uint16(b[i*2:])
	}
	return string(utf16.Decode(runes))
}

// parseAXMLManifestPackage 从二进制 AndroidManifest.xml 中取根节点 manifest 的 package 属性。
func parseAXMLManifestPackage(data []byte) (string, error) {
	// 文件头：ResChunk_header(type=0x0003, headerSize, size)。
	if len(data) < 8 || binary.LittleEndian.Uint16(data[0:2]) != 0x0003 {
		return "", errors.New("not an Android binary XML document")
	}
	headerSize := int(binary.LittleEndian.Uint16(data[2:4]))
	off := headerSize
	if off < 8 || off > len(data) {
		off = 8
	}
	var pool *axmlStringPool
	for off+8 <= len(data) {
		typ := binary.LittleEndian.Uint16(data[off : off+2])
		hsize := int(binary.LittleEndian.Uint16(data[off+2 : off+4]))
		csize := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		if csize < 8 || hsize < 8 || off+csize > len(data) {
			break
		}
		chunk := data[off : off+csize]
		switch typ {
		case axmlChunkStringPool:
			if pool == nil {
				pool, _ = parseAXMLStringPool(chunk)
			}
		case axmlChunkStartElement:
			if pool == nil || hsize < 16 || len(chunk) < hsize+20 {
				break
			}
			// ResXMLTree_attrExt：ns(u32) name(u32) attributeStart(u16) attributeSize(u16)
			// attributeCount(u16) idIndex/classIndex/styleIndex
			nameIdx := binary.LittleEndian.Uint32(chunk[hsize+4 : hsize+8])
			attrStart := int(binary.LittleEndian.Uint16(chunk[hsize+8 : hsize+10]))
			attrSize := int(binary.LittleEndian.Uint16(chunk[hsize+10 : hsize+12]))
			attrCount := int(binary.LittleEndian.Uint16(chunk[hsize+12 : hsize+14]))
			if pool.str(nameIdx) != "manifest" {
				break
			}
			if attrSize < 20 {
				attrSize = 20
			}
			base := hsize + attrStart
			for i := 0; i < attrCount; i++ {
				a := base + i*attrSize
				if a+20 > len(chunk) {
					break
				}
				attrName := pool.str(binary.LittleEndian.Uint32(chunk[a+4 : a+8]))
				if attrName != "package" {
					continue
				}
				rawValue := binary.LittleEndian.Uint32(chunk[a+8 : a+12])
				dataType := chunk[a+15]
				value := binary.LittleEndian.Uint32(chunk[a+16 : a+20])
				if dataType == axmlTypeString && rawValue == 0xFFFFFFFF {
					if s := pool.str(value); s != "" {
						return s, nil
					}
				}
				if rawValue != 0xFFFFFFFF {
					if s := pool.str(rawValue); s != "" {
						return s, nil
					}
				}
				if s := pool.str(value); s != "" {
					return s, nil
				}
			}
		}
		off += csize
	}
	return "", errors.New("package attribute not found in AndroidManifest.xml")
}

// readAPKPackageName 从 .apk（zip）里读取 AndroidManifest.xml 并解析包名。
// 任何解析失败都返回错误，由调用方决定是否降级（安装接口降级为空包名）。
func readAPKPackageName(apkPath string) (string, error) {
	r, err := zip.OpenReader(apkPath)
	if err != nil {
		return "", err
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name != "AndroidManifest.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		data, err := io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		if err != nil {
			return "", err
		}
		return parseAXMLManifestPackage(data)
	}
	return "", errors.New("AndroidManifest.xml not found in apk")
}
