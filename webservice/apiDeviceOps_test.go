package webservice

// 设备操作接口单元测试。
//
// 说明：这些测试用 fakeDeviceBackend 替换真实后端，覆盖请求校验、状态码映射、
// 参数到 KEYCODE 的解析、远端 shell 参数转义等纯逻辑；**不伪造真机结果**。
// 需要真机的行为（screencap 的真实输出、input/settings 是否生效）在
// deviceaccess.go 注释中标注「需真机」，并由人工在 connected device 上验证。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// fakeDeviceBackend 是 deviceController 的内存实现，只记录调用、返回预设结果。
type fakeDeviceBackend struct {
	target     *deviceAccess
	resolveErr error

	keyCode  int
	keyCalls int

	rotation int

	volumeAction   string
	volumeLevelArg *int
	volumeLevel    int
	volumeMuted    bool
	volumeErr      error

	screenshot    []byte
	screenshotErr error

	screenOn  *bool
	screenErr error

	info    *deviceInfo
	infoErr error

	entries []fileEntry
	listErr error

	uploaded    []uploadedFile
	uploadNames []string
	uploadErr   error

	downloadData []byte
	downloadName string
	downloadErr  error

	renamedFrom string
	renamedTo   string
	renameErr   error

	deleted   string
	deleteErr error

	installPkg   string
	installOut   string
	installErr   error
	installNames []string
}

func (f *fakeDeviceBackend) Resolve(deviceID string) (*deviceAccess, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	if strings.TrimSpace(deviceID) == "" {
		return nil, apiErrorf(http.StatusBadRequest, "device_id is required")
	}
	if f.target == nil {
		return nil, apiErrorf(http.StatusNotFound, "device not found")
	}
	return f.target, nil
}

func (f *fakeDeviceBackend) SendKey(ctx context.Context, dev *deviceAccess, code int) error {
	f.keyCalls++
	f.keyCode = code
	return nil
}

func (f *fakeDeviceBackend) SetRotation(ctx context.Context, dev *deviceAccess, userRotation int) error {
	f.rotation = userRotation
	return nil
}

func (f *fakeDeviceBackend) SetVolume(ctx context.Context, dev *deviceAccess, action string, level *int) (int, bool, error) {
	f.volumeAction = action
	f.volumeLevelArg = level
	if f.volumeErr != nil {
		return 0, false, f.volumeErr
	}
	if action == "set" && level != nil {
		f.volumeLevel = *level
	}
	return f.volumeLevel, f.volumeMuted, nil
}

func (f *fakeDeviceBackend) Screenshot(ctx context.Context, dev *deviceAccess) ([]byte, error) {
	if f.screenshotErr != nil {
		return nil, f.screenshotErr
	}
	return f.screenshot, nil
}

func (f *fakeDeviceBackend) SetScreenState(ctx context.Context, dev *deviceAccess, on bool) error {
	if f.screenErr != nil {
		return f.screenErr
	}
	f.screenOn = &on
	return nil
}

func (f *fakeDeviceBackend) Info(ctx context.Context, dev *deviceAccess) (*deviceInfo, error) {
	if f.infoErr != nil {
		return nil, f.infoErr
	}
	return f.info, nil
}

func (f *fakeDeviceBackend) ListDir(ctx context.Context, dev *deviceAccess, dir string) ([]fileEntry, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.entries, nil
}

func (f *fakeDeviceBackend) UploadFiles(ctx context.Context, dev *deviceAccess, dir string, files []*multipart.FileHeader) ([]uploadedFile, error) {
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	for _, fh := range files {
		f.uploadNames = append(f.uploadNames, fh.Filename)
	}
	return f.uploaded, nil
}

func (f *fakeDeviceBackend) DownloadFile(ctx context.Context, dev *deviceAccess, remotePath string) (string, int64, io.ReadCloser, error) {
	if f.downloadErr != nil {
		return "", 0, nil, f.downloadErr
	}
	data := f.downloadData
	name := f.downloadName
	if name == "" {
		name = "download"
	}
	return name, int64(len(data)), io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeDeviceBackend) RenamePath(ctx context.Context, dev *deviceAccess, from, to string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	f.renamedFrom, f.renamedTo = from, to
	return nil
}

func (f *fakeDeviceBackend) DeletePath(ctx context.Context, dev *deviceAccess, target string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = target
	return nil
}

func (f *fakeDeviceBackend) InstallAPK(ctx context.Context, dev *deviceAccess, fh *multipart.FileHeader) (string, string, error) {
	if fh != nil {
		f.installNames = append(f.installNames, fh.Filename)
	}
	if f.installErr != nil {
		return "", "", f.installErr
	}
	return f.installPkg, f.installOut, nil
}

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

func useFakeDeviceBackend(t *testing.T, f *fakeDeviceBackend) {
	t.Helper()
	old := deviceBackend
	deviceBackend = f
	t.Cleanup(func() { deviceBackend = old })
}

func newDeviceOpsTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	wm := &WebMaster{}
	wm.registerDeviceOpsRoutes(r.Group("/api"))
	return r
}

func newFileManagerTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	wm := &WebMaster{}
	wm.registerFileRoutes(r.Group("/api"))
	return r
}

func doJSONRequest(t *testing.T, r http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func assertAPIError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	if _, ok := payload["error"].(string); !ok {
		t.Fatalf(`response has no "error" string: %s`, rec.Body.String())
	}
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	return payload
}

func newFakeDevice() *fakeDeviceBackend {
	return &fakeDeviceBackend{target: &deviceAccess{ID: "test-device", Serial: "R5CW7163HAM"}}
}

// ---------------------------------------------------------------------------
// /api/device/ops/key
// ---------------------------------------------------------------------------

func TestDeviceOpsKeyMissingDeviceID(t *testing.T) {
	useFakeDeviceBackend(t, newFakeDevice())
	r := newDeviceOpsTestRouter()
	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/key", `{"key":"back"}`)
	assertAPIError(t, rec, http.StatusBadRequest)
}

func TestDeviceOpsKeyInvalidJSON(t *testing.T) {
	useFakeDeviceBackend(t, newFakeDevice())
	r := newDeviceOpsTestRouter()
	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/key", `{not-json`)
	assertAPIError(t, rec, http.StatusBadRequest)
}

func TestDeviceOpsKeyUnknownDevice(t *testing.T) {
	fake := newFakeDevice()
	fake.resolveErr = apiErrorf(http.StatusNotFound, `device "ghost" not found`)
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()
	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/key",
		`{"device_id":"ghost","key":"back"}`)
	assertAPIError(t, rec, http.StatusNotFound)
}

func TestDeviceOpsKeySuccess(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/key",
		`{"device_id":"test-device","key":"back"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if payload := decodeJSON(t, rec); payload["ok"] != true {
		t.Fatalf("ok != true: %s", rec.Body.String())
	}
	if fake.keyCalls != 1 || fake.keyCode != 4 {
		t.Fatalf("SendKey calls=%d code=%d, want 1/4", fake.keyCalls, fake.keyCode)
	}
}

func TestDeviceOpsKeycodePassthrough(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/key",
		`{"device_id":"test-device","key":"keycode:26"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.keyCode != 26 {
		t.Fatalf("keycode = %d, want 26", fake.keyCode)
	}
}

func TestDeviceOpsResolveKeyCode(t *testing.T) {
	valid := map[string]int{
		"back": 4, "home": 3, "recents": 187, "power": 26, "lock": 26,
		"volume_up": 24, "volume_down": 25, "mute": 164, "camera": 27,
		"menu": 82, "enter": 66, "delete": 67, "wakeup": 224, "sleep": 223,
		"BACK": 4, " Home ": 3, "keycode:26": 26, "keycode:187": 187,
	}
	for key, want := range valid {
		got, err := resolveDeviceKey(key)
		if err != nil {
			t.Fatalf("resolveDeviceKey(%q) error: %v", key, err)
		}
		if got != want {
			t.Fatalf("resolveDeviceKey(%q) = %d, want %d", key, got, want)
		}
	}
	// 注意 "keycode:26 " 结尾空格会被 TrimSpace 去掉而合法，单独断言：
	for _, key := range []string{"", "shell", "rm -rf /", "keycode:", "keycode:abc", "keycode:0", "keycode:70000", "back;reboot"} {
		if _, err := resolveDeviceKey(key); err == nil {
			t.Fatalf("resolveDeviceKey(%q) should fail", key)
		}
	}
	if got, err := resolveDeviceKey("keycode:26 "); err != nil || got != 26 {
		t.Fatalf("keycode with trailing space: got %d, err=%v; want 26, nil", got, err)
	}
}

// ---------------------------------------------------------------------------
// /api/device/ops/rotate
// ---------------------------------------------------------------------------

func TestDeviceOpsRotate(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	for orientation, want := range map[string]int{"natural": 0, "left": 1, "right": 3, "LEFT": 1} {
		rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/rotate",
			`{"device_id":"test-device","orientation":"`+orientation+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("orientation %q: status = %d; body=%s", orientation, rec.Code, rec.Body.String())
		}
		if fake.rotation != want {
			t.Fatalf("orientation %q: rotation = %d, want %d", orientation, fake.rotation, want)
		}
	}

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/rotate",
		`{"device_id":"test-device","orientation":"diagonal"}`)
	assertAPIError(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// /api/device/ops/volume
// ---------------------------------------------------------------------------

func TestDeviceOpsVolume(t *testing.T) {
	fake := newFakeDevice()
	fake.volumeLevel = 42
	fake.volumeMuted = false
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/volume",
		`{"device_id":"test-device","action":"set","level":42}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["level"] != float64(42) || payload["muted"] != false {
		t.Fatalf("unexpected volume response: %s", rec.Body.String())
	}
	if fake.volumeAction != "set" || fake.volumeLevelArg == nil || *fake.volumeLevelArg != 42 {
		t.Fatalf("backend got action=%q level=%v", fake.volumeAction, fake.volumeLevelArg)
	}

	// 参数校验
	for _, body := range []string{
		`{"device_id":"test-device","action":"set"}`,
		`{"device_id":"test-device","action":"set","level":-1}`,
		`{"device_id":"test-device","action":"set","level":101}`,
		`{"device_id":"test-device","action":"explode"}`,
		`{"device_id":"test-device"}`,
	} {
		rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/volume", body)
		assertAPIError(t, rec, http.StatusBadRequest)
	}

	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/volume",
		`{"device_id":"test-device","action":"up"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("volume up: status = %d; body=%s", rec.Code, rec.Body.String())
	}

	fake.volumeErr = apiErrorf(http.StatusInternalServerError, "dumpsys audio failed")
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/volume",
		`{"device_id":"test-device","action":"mute"}`)
	assertAPIError(t, rec, http.StatusInternalServerError)
}

func TestDeviceOpsVolumePercent(t *testing.T) {
	cases := []struct{ index, max, want int }{
		{0, 15, 0}, {15, 15, 100}, {8, 15, 53}, {1, 15, 7}, {5, 0, 0}, {-3, 10, 0}, {99, 10, 100},
	}
	for _, c := range cases {
		if got := volumePercent(c.index, c.max); got != c.want {
			t.Fatalf("volumePercent(%d,%d) = %d, want %d", c.index, c.max, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// /api/device/ops/screenshot
// ---------------------------------------------------------------------------

func TestDeviceOpsScreenshot(t *testing.T) {
	fake := newFakeDevice()
	png := append([]byte{}, pngSignature...)
	png = append(png, []byte{0, 0, 0, 13, 'I', 'H', 'D', 'R'}...)
	fake.screenshot = png
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screenshot",
		`{"device_id":"test-device"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("body does not match PNG bytes")
	}

	// 空截图视为服务端错误
	fake.screenshot = nil
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screenshot",
		`{"device_id":"test-device"}`)
	assertAPIError(t, rec, http.StatusInternalServerError)

	// 后端错误透传
	fake.screenshotErr = apiErrorf(http.StatusInternalServerError, "screencap failed")
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screenshot",
		`{"device_id":"test-device"}`)
	assertAPIError(t, rec, http.StatusInternalServerError)

	// 缺 device_id
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screenshot", `{}`)
	assertAPIError(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// /api/device/ops/screen-state
// ---------------------------------------------------------------------------

func TestDeviceOpsScreenState(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screen-state",
		`{"device_id":"test-device","on":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["screen_on"] != true {
		t.Fatalf("screen_on != true: %s", rec.Body.String())
	}

	// 缺 on
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screen-state",
		`{"device_id":"test-device"}`)
	assertAPIError(t, rec, http.StatusBadRequest)

	// 后端错误
	fake.screenErr = apiErrorf(http.StatusInternalServerError, "input failed")
	rec = doJSONRequest(t, r, http.MethodPost, "/api/device/ops/screen-state",
		`{"device_id":"test-device","on":false}`)
	assertAPIError(t, rec, http.StatusInternalServerError)
}

// ---------------------------------------------------------------------------
// /api/device/ops/info
// ---------------------------------------------------------------------------

func TestDeviceOpsInfo(t *testing.T) {
	fake := newFakeDevice()
	fake.info = &deviceInfo{
		Model: "SM_F731U", AndroidVersion: "16", SDK: 36,
		Resolution: "1080x2640", Battery: 96, Charging: true,
		Encoders: []string{"c2.qti.avc.encoder"},
	}
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodGet, "/api/device/ops/info?device_id=test-device", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["model"] != "SM_F731U" || payload["android_version"] != "16" {
		t.Fatalf("unexpected info payload: %s", rec.Body.String())
	}
	if payload["sdk"] != float64(36) || payload["battery"] != float64(96) || payload["charging"] != true {
		t.Fatalf("unexpected info payload: %s", rec.Body.String())
	}
	if enc, ok := payload["encoders"].([]any); !ok || len(enc) != 1 {
		t.Fatalf("encoders = %v", payload["encoders"])
	}

	// 缺 device_id → 400（而不是 501）
	rec = doJSONRequest(t, r, http.MethodGet, "/api/device/ops/info", "")
	assertAPIError(t, rec, http.StatusBadRequest)

	// 设备不存在 → 404
	fake.resolveErr = apiErrorf(http.StatusNotFound, `device "local" was not found`)
	rec = doJSONRequest(t, r, http.MethodGet, "/api/device/ops/info?device_id=local", "")
	assertAPIError(t, rec, http.StatusNotFound)
}

func TestDeviceOpsInfoEmptyEncodersNotNull(t *testing.T) {
	fake := newFakeDevice()
	fake.info = &deviceInfo{}
	useFakeDeviceBackend(t, fake)
	r := newDeviceOpsTestRouter()

	rec := doJSONRequest(t, r, http.MethodGet, "/api/device/ops/info?device_id=test-device", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"encoders":[]`) {
		t.Fatalf("encoders should be [] not null: %s", rec.Body.String())
	}
}

// ---------------------------------------------------------------------------
// 设备解析与命令转义
// ---------------------------------------------------------------------------

func TestDeviceOpsADBSerialMatching(t *testing.T) {
	online := []string{"R5CW7163HAM", "10fda345"}
	cases := []struct {
		id   string
		want string
		ok   bool
	}{
		{"R5CW7163HAM", "R5CW7163HAM", true},
		{"10fda345", "10fda345", true},
		{"10fda345_0_0", "10fda345", true},
		{"10fda345_0", "10fda345", true},
		{"android_10fda345", "10fda345", true},
		{"android_10fda345_0_0", "10fda345", true},
		{"ghost", "", false},
		{"", "", false},
		{"10fda3459", "", false},
	}
	for _, c := range cases {
		got, ok := matchADBSerial(c.id, online)
		if ok != c.ok || got != c.want {
			t.Fatalf("matchADBSerial(%q) = (%q,%v), want (%q,%v)", c.id, got, ok, c.want, c.ok)
		}
	}

	cands := adbSerialCandidates("android_10fda345_0_0")
	wantCands := []string{"android_10fda345_0_0", "10fda345_0_0", "android_10fda345", "10fda345"}
	if len(cands) != len(wantCands) {
		t.Fatalf("candidates = %v, want %v", cands, wantCands)
	}
	for i := range wantCands {
		if cands[i] != wantCands[i] {
			t.Fatalf("candidates = %v, want %v", cands, wantCands)
		}
	}
}

func TestDeviceOpsShellJoinQuoting(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"ls", "-lan", "--", "/sdcard/DCIM"}, `'ls' '-lan' '--' '/sdcard/DCIM'`},
		{[]string{"cat", "/sdcard/a b.txt"}, `'cat' '/sdcard/a b.txt'`},
		{[]string{"echo", "a'b"}, `'echo' 'a'\''b'`},
		{[]string{"echo", "x; rm -rf / #"}, `'echo' 'x; rm -rf / #'`},
		{[]string{"echo", "$(reboot)"}, `'echo' '$(reboot)'`},
		{[]string{"echo", "a\nb"}, `'echo' 'a` + "\n" + `b'`},
	}
	for _, c := range cases {
		if got := shellJoin(c.argv); got != c.want {
			t.Fatalf("shellJoin(%v) = %q, want %q", c.argv, got, c.want)
		}
	}
	// 单引号转义函数本身
	if got := remoteQuote("'"); got != `''\'''` {
		t.Fatalf("remoteQuote(\"'\") = %q", got)
	}
}

// ---------------------------------------------------------------------------
// 输出解析
// ---------------------------------------------------------------------------

func TestDeviceOpsStripScreencapPNG(t *testing.T) {
	png := append(append([]byte{}, pngSignature...), []byte("rest")...)
	warned := append([]byte("[Warning] Multiple displays were found, but no display id was specified!\n"), png...)
	got, err := stripScreencapPNG(warned)
	if err != nil {
		t.Fatalf("stripScreencapPNG: %v", err)
	}
	if !bytes.Equal(got, png) {
		t.Fatalf("stripped result mismatch")
	}
	if _, err := stripScreencapPNG([]byte("error: no display")); err == nil {
		t.Fatal("expected error for non-PNG output")
	}
}

func TestDeviceOpsParseWMsize(t *testing.T) {
	cases := map[string]string{
		"Physical size: 1080x2640\n":                           "1080x2640",
		"Physical size: 1080x2640\nOverride size: 720x1560\n":  "720x1560",
		"Override size: 1440x3120\nPhysical size: 1080x2640\n": "1440x3120",
		"":        "",
		"garbage": "",
	}
	for in, want := range cases {
		if got := parseWMsize(in); got != want {
			t.Fatalf("parseWMsize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeviceOpsParseBatteryDump(t *testing.T) {
	full := `Current Battery Service state:
  AC powered: false
  USB powered: true
  Wireless powered: false
  status: 5
  level: 96
`
	level, charging := parseBatteryDump(full)
	if level != 96 || !charging {
		t.Fatalf("parseBatteryDump = (%d,%v), want (96,true)", level, charging)
	}
	discharging := "  AC powered: false\n  USB powered: false\n  status: 3\n  level: 40\n"
	level, charging = parseBatteryDump(discharging)
	if level != 40 || charging {
		t.Fatalf("parseBatteryDump = (%d,%v), want (40,false)", level, charging)
	}
}

func TestDeviceOpsParseAudioVolumeDump(t *testing.T) {
	sample := `- STREAM_MUSIC:
   Muted: false
   Muted Internally: false
   Min: 0
   Max: 15
   streamVolume:8
   Current: 1 (earpiece): 0, 2 (speaker): 8, 40000000 (default): 8
   Devices: speaker(2)
   Volume Group: AUDIO_STREAM_MUSIC

- STREAM_ALARM:
   Muted: true
   Min: 1
   Max: 15
   streamVolume:11
`
	st := parseAudioVolumeDump(sample)
	if !st.Found || st.Muted || st.Min != 0 || st.Max != 15 || st.Index != 8 {
		t.Fatalf("parseAudioVolumeDump = %+v", st)
	}
	if got := volumePercent(st.Index, st.Max); got != 53 {
		t.Fatalf("volumePercent = %d, want 53", got)
	}
	if got := parseAudioVolumeDump("nothing here"); got.Found {
		t.Fatalf("expected not found, got %+v", got)
	}
}
