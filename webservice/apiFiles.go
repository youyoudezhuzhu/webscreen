package webservice

// 文件管理接口（doc/api.md 第 5 节）：浏览 / 上传 / 下载 / 重命名 / 删除 / 安装 APK。
//
// 安全约定（不可协商）：
//   - 所有路径先经 validateDevicePath 做词法规范化 + 白名单根校验（拒绝 `..`、
//     相对路径、控制字符、逃出 /sdcard 等允许根）；
//   - 设备端解析符号链接后再校验一次（见 deviceaccess.go 的 resolvePath），
//     防止通过设备上的符号链接逃逸；
//   - 路径从不拼进 shell 命令：NAS 模式用 adb push/pull/exec 的参数数组，
//     本机模式直接 exec 参数数组；远端 shell 参数统一由 shellJoin 单引号转义；
//   - 上传限制单文件 512MB、去掉文件名里的路径分隔符；APK 只接受 .apk。

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// registerFileRoutes wires the file-manager endpoints.
func (wm *WebMaster) registerFileRoutes(api *gin.RouterGroup) {
	files := api.Group("/files")
	{
		files.GET("/list", wm.handleFileList)
		files.POST("/upload", wm.handleFileUpload)
		files.GET("/download", wm.handleFileDownload)
		files.POST("/rename", wm.handleFileRename)
		files.POST("/delete", wm.handleFileDelete)
		files.POST("/install-apk", wm.handleInstallAPK)
	}
}

// fileManagerFormValue 取 multipart 表单里的第一个值。
func fileManagerFormValue(c *gin.Context, key string) string {
	if c.Request == nil || c.Request.MultipartForm == nil {
		return ""
	}
	if values := c.Request.MultipartForm.Value[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// parseFileManagerMultipart 读取 multipart 表单，并先给整个请求体套上大小上限，
// 避免超大上传把 NAS 磁盘写满（解析阶段就会中止）。
func parseFileManagerMultipart(c *gin.Context) error {
	if c.Request == nil {
		return apiErrorf(http.StatusBadRequest, "request body is required")
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadBodyBytes)
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		return apiErrorf(http.StatusBadRequest, "invalid or too large multipart upload: %v", err)
	}
	if c.Request.MultipartForm == nil {
		return apiErrorf(http.StatusBadRequest, "multipart form is required")
	}
	return nil
}

// collectMultipartFiles 汇总 "file"（以及兼容用的 "files"）字段。
// 文件名/大小校验在调用方做；这里只负责收集。
func collectMultipartFiles(c *gin.Context) []*multipart.FileHeader {
	if c.Request == nil || c.Request.MultipartForm == nil {
		return nil
	}
	form := c.Request.MultipartForm
	var files []*multipart.FileHeader
	files = append(files, form.File["file"]...)
	files = append(files, form.File["files"]...)
	return files
}

// GET /api/files/list?device_id=...&path=/sdcard
func (wm *WebMaster) handleFileList(c *gin.Context) {
	dev, ok := resolveDeviceParam(c, c.Query("device_id"))
	if !ok {
		return
	}
	dir, err := validateDevicePath(c.DefaultQuery("path", "/sdcard"))
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	entries, err := deviceBackend.ListDir(c.Request.Context(), dev, dir)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if entries == nil {
		entries = []fileEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"path": dir, "entries": entries})
}

// POST /api/files/upload   multipart: device_id, path, file（可多文件）
func (wm *WebMaster) handleFileUpload(c *gin.Context) {
	if err := parseFileManagerMultipart(c); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, fileManagerFormValue(c, "device_id"))
	if !ok {
		return
	}
	dir, err := validateDevicePath(defaultIfEmpty(fileManagerFormValue(c, "path"), "/sdcard"))
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	files := collectMultipartFiles(c)
	if len(files) == 0 {
		respondDeviceError(c, apiErrorf(http.StatusBadRequest,
			`multipart field "file" is required`))
		return
	}
	for _, fh := range files {
		name, err := validateUploadFile(fh)
		if err != nil {
			respondDeviceError(c, err)
			return
		}
		// 让后端拿到干净基名（后端也会再次校验，双保险）。
		fh.Filename = name
	}
	uploaded, err := deviceBackend.UploadFiles(c.Request.Context(), dev, dir, files)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if uploaded == nil {
		uploaded = []uploadedFile{}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "path": dir, "uploaded": uploaded})
}

// GET /api/files/download?device_id=...&path=/sdcard/a.txt
func (wm *WebMaster) handleFileDownload(c *gin.Context) {
	dev, ok := resolveDeviceParam(c, c.Query("device_id"))
	if !ok {
		return
	}
	rawPath := strings.TrimSpace(c.Query("path"))
	if rawPath == "" {
		respondDeviceError(c, apiErrorf(http.StatusBadRequest, "path is required"))
		return
	}
	clean, err := validateDevicePath(rawPath)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	name, size, data, err := deviceBackend.DownloadFile(c.Request.Context(), dev, clean)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	defer data.Close()

	if name == "" {
		name = "download"
	}
	c.Header("Content-Disposition", contentDisposition(name))
	c.Header("Content-Type", "application/octet-stream")
	if size >= 0 {
		c.Header("Content-Length", strconv.FormatInt(size, 10))
	}
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, data); err != nil {
		// 响应头已发出，只能在服务端记录；客户端会看到截断的流。
		respondDeviceError(c, fmt.Errorf("streaming download failed: %w", err))
	}
}

// POST /api/files/rename   {"device_id":"...","from":"/sdcard/a","to":"/sdcard/b"}
func (wm *WebMaster) handleFileRename(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
		From     string `json:"from"`
		To       string `json:"to"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	from, err := validateDevicePath(req.From)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	to, err := validateDevicePath(req.To)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if err := deviceBackend.RenamePath(c.Request.Context(), dev, from, to); err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "from": from, "to": to})
}

// POST /api/files/delete   {"device_id":"...","path":"/sdcard/a"}
func (wm *WebMaster) handleFileDelete(c *gin.Context) {
	var req struct {
		DeviceID string `json:"device_id"`
		Path     string `json:"path"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, req.DeviceID)
	if !ok {
		return
	}
	clean, err := validateDevicePath(req.Path)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	if err := deviceBackend.DeletePath(c.Request.Context(), dev, clean); err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "path": clean})
}

// POST /api/files/install-apk   multipart: device_id, file（.apk）
func (wm *WebMaster) handleInstallAPK(c *gin.Context) {
	if err := parseFileManagerMultipart(c); err != nil {
		respondDeviceError(c, err)
		return
	}
	dev, ok := resolveDeviceParam(c, fileManagerFormValue(c, "device_id"))
	if !ok {
		return
	}
	files := collectMultipartFiles(c)
	if len(files) == 0 {
		respondDeviceError(c, apiErrorf(http.StatusBadRequest,
			`multipart field "file" is required`))
		return
	}
	// 一次只安装一个 APK，多余文件忽略。
	fh := files[0]
	if _, err := validateAPKFile(fh); err != nil {
		respondDeviceError(c, err)
		return
	}
	pkg, output, err := deviceBackend.InstallAPK(c.Request.Context(), dev, fh)
	if err != nil {
		respondDeviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "package": pkg, "output": output})
}

func defaultIfEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// contentDisposition 生成下载响应的 Content-Disposition。
// 纯 ASCII 文件名直接引用；含非 ASCII 时额外给出 RFC 5987 的 filename*。
func contentDisposition(name string) string {
	safe := strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if safe == "" {
		safe = "download"
	}
	ascii := true
	for _, r := range safe {
		if r > 0x7e {
			ascii = false
			break
		}
	}
	if ascii {
		return fmt.Sprintf(`attachment; filename="%s"`, safe)
	}
	return fmt.Sprintf(`attachment; filename="download"; filename*=UTF-8''%s`, url.PathEscape(safe))
}
