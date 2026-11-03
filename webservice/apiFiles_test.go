package webservice

// 文件管理接口单元测试。
//
// 覆盖：路径规范化/越界拒绝、符号链接逃逸（本机模式真实文件系统 + 临时目录）、
// 上传文件名清洗与大小限制、下载/重命名/删除/安装 APK 的参数校验与状态码、
// adb `ls -lan` 输出解析、APK 包名（二进制 AndroidManifest.xml）解析。
//
// 真机相关的部分（adb push/pull 实际传输、pm install）不在此伪造，由人工在
// 有设备的环境单独验证；测试中用 fakeDeviceBackend 验证 handler → 后端的契约。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// 辅助
// ---------------------------------------------------------------------------

type testUploadFile struct {
	field   string
	name    string
	content string
}

func doMultipartRequest(t *testing.T, r http.Handler, target string, fields map[string]string, files []testUploadFile) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatalf("WriteField: %v", err)
		}
	}
	for _, f := range files {
		field := f.field
		if field == "" {
			field = "file"
		}
		fw, err := w.CreateFormFile(field, f.name)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := fw.Write([]byte(f.content)); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, target, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func overrideUploadLimits(t *testing.T, fileBytes, bodyBytes int64) {
	t.Helper()
	oldFile, oldBody := maxUploadFileBytes, maxUploadBodyBytes
	maxUploadFileBytes, maxUploadBodyBytes = fileBytes, bodyBytes
	t.Cleanup(func() {
		maxUploadFileBytes, maxUploadBodyBytes = oldFile, oldBody
	})
}

func overrideAPKLimit(t *testing.T, limit int64) {
	t.Helper()
	old := maxAPKFileBytes
	maxAPKFileBytes = limit
	t.Cleanup(func() { maxAPKFileBytes = old })
}

func apiStatusOf(err error) int {
	var ae *apiError
	if err == nil {
		return 0
	}
	if !errors.As(err, &ae) {
		return -1
	}
	return ae.status
}

// ---------------------------------------------------------------------------
// /api/files/list
// ---------------------------------------------------------------------------

func TestFileManagerList(t *testing.T) {
	fake := newFakeDevice()
	fake.entries = []fileEntry{
		{Name: "DCIM", Path: "/sdcard/DCIM", Dir: true, Size: 0, Mtime: "2026-11-03T15:00:00+08:00"},
		{Name: "a.txt", Path: "/sdcard/a.txt", Dir: false, Size: 12, Mtime: "2026-11-03T15:00:00+08:00"},
	}
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doJSONRequest(t, r, http.MethodGet, "/api/files/list?device_id=test-device&path=/sdcard", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["path"] != "/sdcard" {
		t.Fatalf("path = %v", payload["path"])
	}
	entries, ok := payload["entries"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("entries = %v", payload["entries"])
	}

	// 缺 device_id → 400
	rec = doJSONRequest(t, r, http.MethodGet, "/api/files/list?path=/sdcard", "")
	assertAPIError(t, rec, http.StatusBadRequest)

	// 路径穿越 → 403
	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/list?device_id=test-device&path="+urlQueryEscape("/sdcard/../../etc/passwd"), "")
	assertAPIError(t, rec, http.StatusForbidden)

	// 白名单外绝对路径 → 403
	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/list?device_id=test-device&path="+urlQueryEscape("/etc/passwd"), "")
	assertAPIError(t, rec, http.StatusForbidden)

	// 目录不存在 → 404（后端错误透传）
	fake.listErr = apiErrorf(http.StatusNotFound, "directory does not exist")
	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/list?device_id=test-device&path="+urlQueryEscape("/sdcard/nope"), "")
	assertAPIError(t, rec, http.StatusNotFound)
}

// urlQueryEscape 用于构造带路径的查询字符串，模拟浏览器/前端编码。
func urlQueryEscape(s string) string { return url.QueryEscape(s) }

// ---------------------------------------------------------------------------
// 路径校验（纯函数）
// ---------------------------------------------------------------------------

func TestFileManagerValidateDevicePath(t *testing.T) {
	valid := map[string]string{
		"/sdcard":                      "/sdcard",
		"/sdcard/":                     "/sdcard",
		"/sdcard/DCIM/photo.jpg":       "/sdcard/DCIM/photo.jpg",
		"/sdcard/a b/c d.txt":          "/sdcard/a b/c d.txt",
		"/sdcard/./DCIM":               "/sdcard/DCIM",
		"/storage/emulated/0":          "/storage/emulated/0",
		"/storage/emulated/0/Download": "/storage/emulated/0/Download",
		"/storage/self/primary/x":      "/storage/self/primary/x",
		"/mnt/sdcard/x":                "/mnt/sdcard/x",
		"/data/local/tmp":              "/data/local/tmp",
		"/data/local/tmp/a.txt":        "/data/local/tmp/a.txt",
		"/data/media/0/x":              "/data/media/0/x",
	}
	for raw, want := range valid {
		got, err := validateDevicePath(raw)
		if err != nil {
			t.Fatalf("validateDevicePath(%q) error: %v", raw, err)
		}
		if got != want {
			t.Fatalf("validateDevicePath(%q) = %q, want %q", raw, got, want)
		}
	}

	invalid := []struct {
		path string
		want int
	}{
		{"", http.StatusBadRequest},
		{"relative/path", http.StatusBadRequest},
		{"/sdcard/\x00abc", http.StatusBadRequest},
		{"/sdcard/a\x01b", http.StatusBadRequest},
		{"/sdcard/a\nb", http.StatusBadRequest},
		{"/sdcard/../../etc/passwd", http.StatusForbidden},
		{"/sdcard/..", http.StatusForbidden},
		{"/sdcard/../../../data/local/tmp/x", http.StatusForbidden},
		{"/sdcard/sub/../x", http.StatusForbidden},
		{"/etc/passwd", http.StatusForbidden},
		{"/system/bin/sh", http.StatusForbidden},
		{"/", http.StatusForbidden},
		{"/sdcardX", http.StatusForbidden},
		{"/storage/emulated", http.StatusForbidden},
		{"/mnt/sdcard2", http.StatusForbidden},
		{"/data/local", http.StatusForbidden},
	}
	for _, c := range invalid {
		_, err := validateDevicePath(c.path)
		if err == nil {
			t.Fatalf("validateDevicePath(%q) should fail", c.path)
		}
		if got := apiStatusOf(err); got != c.want {
			t.Fatalf("validateDevicePath(%q) status = %d, want %d (err=%v)", c.path, got, c.want, err)
		}
	}
}

// ---------------------------------------------------------------------------
// 上传文件校验（纯函数）
// ---------------------------------------------------------------------------

func TestFileManagerValidateUploadAndAPK(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		size     int64
		wantName string
		wantErr  int
	}{
		{"plain", "a.txt", 10, "a.txt", 0},
		{"path stripped", "../evil.txt", 10, "evil.txt", 0},
		{"windows path stripped", `C:\Users\x\a.txt`, 10, "a.txt", 0},
		{"slash stripped", "/etc/passwd", 10, "passwd", 0},
		{"dot dot", "..", 10, "", http.StatusBadRequest},
		{"dot", ".", 10, "", http.StatusBadRequest},
		{"empty", "", 10, "", http.StatusBadRequest},
		{"too large", "big.bin", 10, "", http.StatusBadRequest},
	}
	// 文件名清洗：用较大的上限，只关注名字本身。
	overrideUploadLimits(t, 1<<20, 1<<20)
	for _, c := range cases {
		if c.name == "too large" {
			continue // 单独用一个小上限验证
		}
		fh := &multipart.FileHeader{Filename: c.filename, Size: c.size}
		got, err := validateUploadFile(fh)
		if c.wantErr != 0 {
			if err == nil {
				t.Fatalf("%s: expected error, got name %q", c.name, got)
			}
			if apiStatusOf(err) != c.wantErr {
				t.Fatalf("%s: status = %d, want %d", c.name, apiStatusOf(err), c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		if got != c.wantName {
			t.Fatalf("%s: name = %q, want %q", c.name, got, c.wantName)
		}
	}

	// 单文件大小上限：4 字节。
	overrideUploadLimits(t, 4, 1<<20)
	_, err := validateUploadFile(&multipart.FileHeader{Filename: "big.bin", Size: 10})
	if err == nil || apiStatusOf(err) != http.StatusBadRequest {
		t.Fatalf("oversized upload = %v, want 400", err)
	}

	// APK 校验
	overrideAPKLimit(t, 8)
	apkCases := []struct {
		filename string
		size     int64
		wantErr  int
	}{
		{"app.apk", 8, 0},
		{"APP.APK", 8, 0},
		{"app.txt", 8, http.StatusBadRequest},
		{"app.apk", 9, http.StatusBadRequest},
		{"", 8, http.StatusBadRequest},
	}
	for _, c := range apkCases {
		_, err := validateAPKFile(&multipart.FileHeader{Filename: c.filename, Size: c.size})
		if c.wantErr == 0 {
			if err != nil {
				t.Fatalf("validateAPKFile(%q) unexpected error: %v", c.filename, err)
			}
			continue
		}
		if err == nil || apiStatusOf(err) != c.wantErr {
			t.Fatalf("validateAPKFile(%q,%d) = %v, want status %d", c.filename, c.size, err, c.wantErr)
		}
	}
}

// ---------------------------------------------------------------------------
// 本机模式符号链接逃逸
// ---------------------------------------------------------------------------

func TestFileManagerLocalSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", base, err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(root, "root", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	safeRoot := filepath.Join(root, "root")
	if err := os.WriteFile(filepath.Join(safeRoot, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(safeRoot, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(safeRoot, "linkdir")); err != nil {
		t.Fatal(err)
	}

	oldRoots := fileAllowedRoots
	fileAllowedRoots = []string{safeRoot}
	t.Cleanup(func() { fileAllowedRoots = oldRoots })

	resolveAndValidate := func(p string) error {
		real := resolveLocalPathSymlinks(p)
		_, err := validateDevicePath(real)
		return err
	}

	// 正常路径（含尚不存在的文件，父目录已解析）
	for _, p := range []string{
		filepath.Join(safeRoot, "ok.txt"),
		filepath.Join(safeRoot, "sub", "new-file.txt"),
	} {
		if err := resolveAndValidate(p); err != nil {
			t.Fatalf("resolveAndValidate(%q) = %v, want nil", p, err)
		}
	}

	// 符号链接逃逸（指向允许根之外的文件/目录）
	for _, p := range []string{
		filepath.Join(safeRoot, "link.txt"),
		filepath.Join(safeRoot, "linkdir", "secret.txt"),
	} {
		err := resolveAndValidate(p)
		if err == nil {
			t.Fatalf("resolveAndValidate(%q) should fail (symlink escape)", p)
		}
		if got := apiStatusOf(err); got != http.StatusForbidden {
			t.Fatalf("resolveAndValidate(%q) status = %d, want 403", p, got)
		}
	}
}

// ---------------------------------------------------------------------------
// /api/files/upload
// ---------------------------------------------------------------------------

func TestFileManagerUpload(t *testing.T) {
	fake := newFakeDevice()
	fake.uploaded = []uploadedFile{{Name: "a.txt", Size: 3}, {Name: "evil.txt", Size: 5}}
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/sdcard"},
		[]testUploadFile{
			{name: "a.txt", content: "abc"},
			{name: "../evil.txt", content: "12345"},
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	uploaded, ok := payload["uploaded"].([]any)
	if !ok || len(uploaded) != 2 {
		t.Fatalf("uploaded = %v", payload["uploaded"])
	}
	// handler 必须把文件名清洗成基名再交给后端
	if len(fake.uploadNames) != 2 || fake.uploadNames[0] != "a.txt" || fake.uploadNames[1] != "evil.txt" {
		t.Fatalf("backend got file names %v, want [a.txt evil.txt]", fake.uploadNames)
	}

	// 缺 device_id
	rec = doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"path": "/sdcard"},
		[]testUploadFile{{name: "a.txt", content: "x"}})
	assertAPIError(t, rec, http.StatusBadRequest)

	// 缺文件字段
	rec = doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/sdcard"}, nil)
	assertAPIError(t, rec, http.StatusBadRequest)

	// 目标目录越界
	rec = doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/etc"},
		[]testUploadFile{{name: "a.txt", content: "x"}})
	assertAPIError(t, rec, http.StatusForbidden)

	// 后端失败透传
	fake.uploadErr = apiErrorf(http.StatusInternalServerError, "adb push failed")
	rec = doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/sdcard"},
		[]testUploadFile{{name: "a.txt", content: "x"}})
	assertAPIError(t, rec, http.StatusInternalServerError)
}

func TestFileManagerUploadSizeLimits(t *testing.T) {
	fake := newFakeDevice()
	fake.uploaded = []uploadedFile{{Name: "a.txt", Size: 3}}
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	// 单文件超过上限 → 400
	overrideUploadLimits(t, 4, 1<<20)
	rec := doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/sdcard"},
		[]testUploadFile{{name: "a.txt", content: "1234567890"}})
	assertAPIError(t, rec, http.StatusBadRequest)

	// 整个请求体过大 → 解析阶段就 400
	overrideUploadLimits(t, 1<<20, 64)
	rec = doMultipartRequest(t, r, "/api/files/upload",
		map[string]string{"device_id": "test-device", "path": "/sdcard"},
		[]testUploadFile{{name: "a.txt", content: strings.Repeat("x", 4096)}})
	assertAPIError(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// /api/files/download
// ---------------------------------------------------------------------------

func TestFileManagerDownload(t *testing.T) {
	fake := newFakeDevice()
	fake.downloadName = "a.txt"
	fake.downloadData = []byte("hello world")
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doJSONRequest(t, r, http.MethodGet,
		"/api/files/download?device_id=test-device&path="+urlQueryEscape("/sdcard/a.txt"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "hello world" {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="a.txt"`) {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "11" {
		t.Fatalf("Content-Length = %q", cl)
	}

	// 缺 path / 缺 device / 路径穿越
	rec = doJSONRequest(t, r, http.MethodGet, "/api/files/download?device_id=test-device", "")
	assertAPIError(t, rec, http.StatusBadRequest)

	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/download?path="+urlQueryEscape("/sdcard/a.txt"), "")
	assertAPIError(t, rec, http.StatusBadRequest)

	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/download?device_id=test-device&path="+urlQueryEscape("/sdcard/../../etc/passwd"), "")
	assertAPIError(t, rec, http.StatusForbidden)

	// 后端 404 透传
	fake.downloadErr = apiErrorf(http.StatusNotFound, "file does not exist")
	rec = doJSONRequest(t, r, http.MethodGet,
		"/api/files/download?device_id=test-device&path="+urlQueryEscape("/sdcard/nope"), "")
	assertAPIError(t, rec, http.StatusNotFound)
}

// ---------------------------------------------------------------------------
// /api/files/rename、/api/files/delete
// ---------------------------------------------------------------------------

func TestFileManagerRename(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/files/rename",
		`{"device_id":"test-device","from":"/sdcard/a","to":"/sdcard/b"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.renamedFrom != "/sdcard/a" || fake.renamedTo != "/sdcard/b" {
		t.Fatalf("backend got from=%q to=%q", fake.renamedFrom, fake.renamedTo)
	}

	// from 或 to 越界
	for _, body := range []string{
		`{"device_id":"test-device","from":"/sdcard/../../etc/passwd","to":"/sdcard/b"}`,
		`{"device_id":"test-device","from":"/sdcard/a","to":"/etc/b"}`,
		`{"device_id":"test-device","from":"/sdcard/a"}`,
		`{"device_id":"test-device","to":"/sdcard/b"}`,
		`{"device_id":"test-device"}`,
	} {
		rec := doJSONRequest(t, r, http.MethodPost, "/api/files/rename", body)
		want := http.StatusBadRequest
		if strings.Contains(body, "passwd") || strings.Contains(body, `"/etc/b"`) {
			want = http.StatusForbidden
		}
		assertAPIError(t, rec, want)
	}
}

func TestFileManagerDelete(t *testing.T) {
	fake := newFakeDevice()
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doJSONRequest(t, r, http.MethodPost, "/api/files/delete",
		`{"device_id":"test-device","path":"/sdcard/DCIM"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.deleted != "/sdcard/DCIM" {
		t.Fatalf("backend got path %q", fake.deleted)
	}

	for _, body := range []string{
		`{"device_id":"test-device","path":"/sdcard/../../etc/passwd"}`,
		`{"device_id":"test-device","path":"/etc/passwd"}`,
		`{"device_id":"test-device","path":""}`,
	} {
		rec := doJSONRequest(t, r, http.MethodPost, "/api/files/delete", body)
		want := http.StatusBadRequest
		if strings.Contains(body, "passwd") {
			want = http.StatusForbidden
		}
		assertAPIError(t, rec, want)
	}
}

// ---------------------------------------------------------------------------
// /api/files/install-apk
// ---------------------------------------------------------------------------

func TestFileManagerInstallAPK(t *testing.T) {
	fake := newFakeDevice()
	fake.installPkg = "com.example.app"
	fake.installOut = "Success"
	useFakeDeviceBackend(t, fake)
	r := newFileManagerTestRouter()

	rec := doMultipartRequest(t, r, "/api/files/install-apk",
		map[string]string{"device_id": "test-device"},
		[]testUploadFile{{name: "app.apk", content: "fake-apk-bytes"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["package"] != "com.example.app" || payload["output"] != "Success" {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}

	// 非 .apk → 400
	rec = doMultipartRequest(t, r, "/api/files/install-apk",
		map[string]string{"device_id": "test-device"},
		[]testUploadFile{{name: "app.txt", content: "x"}})
	assertAPIError(t, rec, http.StatusBadRequest)

	// 缺文件 → 400
	rec = doMultipartRequest(t, r, "/api/files/install-apk",
		map[string]string{"device_id": "test-device"}, nil)
	assertAPIError(t, rec, http.StatusBadRequest)

	// 缺 device_id → 400
	rec = doMultipartRequest(t, r, "/api/files/install-apk",
		map[string]string{},
		[]testUploadFile{{name: "app.apk", content: "x"}})
	assertAPIError(t, rec, http.StatusBadRequest)

	// APK 过大 → 400
	overrideAPKLimit(t, 4)
	rec = doMultipartRequest(t, r, "/api/files/install-apk",
		map[string]string{"device_id": "test-device"},
		[]testUploadFile{{name: "app.apk", content: "1234567890"}})
	assertAPIError(t, rec, http.StatusBadRequest)
}

// ---------------------------------------------------------------------------
// Content-Disposition
// ---------------------------------------------------------------------------

func TestFileManagerContentDisposition(t *testing.T) {
	if got := contentDisposition("a.txt"); got != `attachment; filename="a.txt"` {
		t.Fatalf("contentDisposition(a.txt) = %q", got)
	}
	got := contentDisposition("中文 名.txt")
	if !strings.HasPrefix(got, `attachment; filename="download"; filename*=UTF-8''`) {
		t.Fatalf("contentDisposition(non-ascii) = %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("contentDisposition must not contain control chars: %q", got)
	}
	if got := contentDisposition(`a"b.txt`); strings.Contains(got, `"a"b.txt"`) {
		t.Fatalf("quote was not stripped: %q", got)
	}
	if got := contentDisposition(""); got != `attachment; filename="download"` {
		t.Fatalf("contentDisposition(\"\") = %q", got)
	}
}

// ---------------------------------------------------------------------------
// ls -lan 解析
// ---------------------------------------------------------------------------

func TestFileManagerParseLsLong(t *testing.T) {
	sample := `total 3737
drwxrws---  2 10307 1023       3452 2025-11-10 14:08 Alarms
-rw-rw----  1 10307 1023   21609107 2026-09-22 01:31 AndroMeld.apk
drwxrwx--x.  3 10307 1023       3452 2026-10-09 01:43 .hidden dir
lrwxrwxrwx  1     0    0         21 2022-01-01 08:00 sdcard -> /storage/self/primary
-rw-rw----  1 10307 1023         32 2026-07-28 13:07 a file with spaces.txt
drwxrwx--x  2     0    0       3452 2026-10-09 01:43 .
drwxrwx--x  2     0    0       3452 2026-10-09 01:43 ..
`
	entries := parseLsLong(sample, "/sdcard")
	if len(entries) != 5 {
		t.Fatalf("got %d entries, want 5: %+v", len(entries), entries)
	}
	byName := make(map[string]fileEntry, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}
	if e := byName["Alarms"]; !e.Dir || e.Path != "/sdcard/Alarms" {
		t.Fatalf("Alarms entry = %+v", e)
	}
	if e := byName["AndroMeld.apk"]; e.Dir || e.Size != 21609107 {
		t.Fatalf("AndroMeld.apk entry = %+v", e)
	}
	if e := byName["a file with spaces.txt"]; e.Size != 32 || !strings.Contains(e.Mtime, "2026-07-28T13:07") {
		t.Fatalf("file with spaces entry = %+v", e)
	}
	if e := byName["sdcard"]; e.Name != "sdcard" || e.Path != "/sdcard/sdcard" || e.Dir {
		t.Fatalf("symlink entry = %+v", e)
	}
	if _, ok := byName["."]; ok {
		t.Fatal(". must be skipped")
	}
	if _, ok := byName[".."]; ok {
		t.Fatal(".. must be skipped")
	}
	// 目录排在前、同类按名称（大小写不敏感）排序
	if !entries[0].Dir || !entries[1].Dir {
		t.Fatalf("directories should be sorted first: %+v", entries)
	}
	if entries[2].Name != "a file with spaces.txt" || entries[3].Name != "AndroMeld.apk" {
		t.Fatalf("file ordering = %q, %q", entries[2].Name, entries[3].Name)
	}

	// 非 ls 输出应当被忽略而不是 panic
	if got := parseLsLong("ls: /x: No such file or directory\n", "/x"); len(got) != 0 {
		t.Fatalf("expected 0 entries, got %+v", got)
	}
}

// ---------------------------------------------------------------------------
// APK 包名解析（二进制 AndroidManifest.xml）
// ---------------------------------------------------------------------------

// buildTestAXMLManifest 构造一个最小的二进制 AndroidManifest.xml：
// 文件头 + UTF-8 字符串池（manifest/package/<pkg>）+ 一个带 package 属性的
// manifest start element。用于在无真机/无 APK 的环境验证 AXML 解析器。
func buildTestAXMLManifest(t *testing.T, pkg string) []byte {
	t.Helper()
	poolStrings := []string{"manifest", "package", pkg}

	var stringData bytes.Buffer
	offsets := make([]uint32, len(poolStrings))
	for i, s := range poolStrings {
		offsets[i] = uint32(stringData.Len())
		b := []byte(s)
		if len(b) > 0x7f {
			t.Fatalf("test string too long")
		}
		stringData.WriteByte(byte(len(b))) // UTF-16 length（换算成字节恰好相同）
		stringData.WriteByte(byte(len(b))) // UTF-8 byte length
		stringData.Write(b)
		stringData.WriteByte(0)
	}
	const poolHeaderSize = 28
	stringsStart := poolHeaderSize + 4*len(poolStrings)
	poolSize := stringsStart + stringData.Len()
	pool := make([]byte, poolSize)
	binary.LittleEndian.PutUint16(pool[0:], axmlChunkStringPool)
	binary.LittleEndian.PutUint16(pool[2:], poolHeaderSize)
	binary.LittleEndian.PutUint32(pool[4:], uint32(poolSize))
	binary.LittleEndian.PutUint32(pool[8:], uint32(len(poolStrings)))
	binary.LittleEndian.PutUint32(pool[12:], 0)     // styleCount
	binary.LittleEndian.PutUint32(pool[16:], 0x100) // UTF8_FLAG
	binary.LittleEndian.PutUint32(pool[20:], uint32(stringsStart))
	binary.LittleEndian.PutUint32(pool[24:], 0) // stylesStart
	for i, off := range offsets {
		binary.LittleEndian.PutUint32(pool[poolHeaderSize+i*4:], off)
	}
	copy(pool[stringsStart:], stringData.Bytes())

	const elementHeaderSize = 16
	const attrExtSize = 20
	const attrSize = 20
	elementSize := elementHeaderSize + attrExtSize + attrSize
	el := make([]byte, elementSize)
	binary.LittleEndian.PutUint16(el[0:], axmlChunkStartElement)
	binary.LittleEndian.PutUint16(el[2:], elementHeaderSize)
	binary.LittleEndian.PutUint32(el[4:], uint32(elementSize))
	binary.LittleEndian.PutUint32(el[8:], 0)           // lineNumber
	binary.LittleEndian.PutUint32(el[12:], 0xFFFFFFFF) // comment
	// ResXMLTree_attrExt @16
	binary.LittleEndian.PutUint32(el[16:], 0xFFFFFFFF) // ns
	binary.LittleEndian.PutUint32(el[20:], 0)          // name = "manifest"
	binary.LittleEndian.PutUint16(el[24:], attrExtSize)
	binary.LittleEndian.PutUint16(el[26:], attrSize)
	binary.LittleEndian.PutUint16(el[28:], 1) // attributeCount
	binary.LittleEndian.PutUint16(el[30:], 0) // idIndex
	binary.LittleEndian.PutUint16(el[32:], 0) // classIndex
	binary.LittleEndian.PutUint16(el[34:], 0) // styleIndex
	// ResXMLTree_attribute @36
	binary.LittleEndian.PutUint32(el[36:], 0xFFFFFFFF) // ns
	binary.LittleEndian.PutUint32(el[40:], 1)          // name = "package"
	binary.LittleEndian.PutUint32(el[44:], 2)          // rawValue = pkg
	binary.LittleEndian.PutUint16(el[48:], 8)          // typedValue.size
	el[50] = 0                                         // res0
	el[51] = axmlTypeString
	binary.LittleEndian.PutUint32(el[52:], 2) // typedValue.data = pkg

	total := 8 + len(pool) + len(el)
	out := make([]byte, total)
	binary.LittleEndian.PutUint16(out[0:], 0x0003) // RES_XML_TYPE
	binary.LittleEndian.PutUint16(out[2:], 8)
	binary.LittleEndian.PutUint32(out[4:], uint32(total))
	copy(out[8:], pool)
	copy(out[8+len(pool):], el)
	return out
}

func TestFileManagerAPKPackageName(t *testing.T) {
	const pkg = "com.example.webscreen"
	data := buildTestAXMLManifest(t, pkg)
	got, err := parseAXMLManifestPackage(data)
	if err != nil {
		t.Fatalf("parseAXMLManifestPackage: %v", err)
	}
	if got != pkg {
		t.Fatalf("package = %q, want %q", got, pkg)
	}

	for _, bad := range [][]byte{
		nil,
		[]byte("not a binary xml"),
		buildTestAXMLManifest(t, pkg)[:20],
	} {
		if _, err := parseAXMLManifestPackage(bad); err == nil {
			t.Fatalf("parseAXMLManifestPackage(%q) should fail", bad)
		}
	}
}

// TestFileManagerAPKPackageNameRealAPK 用真实 APK 验证 AXML 解析器（默认跳过）。
// 无设备/CI 环境没有 APK，必须显式指定：
//
//	WEBS_TEST_APK=/path/to/app.apk go test ./webservice/ -run TestFileManagerAPKPackageNameRealAPK -v
func TestFileManagerAPKPackageNameRealAPK(t *testing.T) {
	apk := os.Getenv("WEBS_TEST_APK")
	if apk == "" {
		t.Skip("set WEBS_TEST_APK=/path/to/app.apk to validate the AXML parser against a real APK")
	}
	if _, err := os.Stat(apk); err != nil {
		t.Skipf("WEBS_TEST_APK does not exist: %v", err)
	}
	pkg, err := readAPKPackageName(apk)
	if err != nil {
		t.Fatalf("readAPKPackageName(%q): %v", apk, err)
	}
	if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`).MatchString(pkg) {
		t.Fatalf("unexpected package name %q", pkg)
	}
	t.Logf("parsed package %q from %s", pkg, apk)
}
