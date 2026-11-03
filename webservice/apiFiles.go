package webservice

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// registerFileRoutes wires the file-manager endpoints.
//
// OWNERSHIP: this file is implemented by the file-manager work stream (upload,
// download, browse, rename, delete, APK install). Security requirements are
// non-negotiable: every path must be validated against path traversal, the
// operation must be bound to an authorised device, and the file API must be
// separable from plain screen control.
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

func (wm *WebMaster) handleFileList(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "file listing is not implemented yet"})
}

func (wm *WebMaster) handleFileUpload(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "file upload is not implemented yet"})
}

func (wm *WebMaster) handleFileDownload(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "file download is not implemented yet"})
}

func (wm *WebMaster) handleFileRename(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "file rename is not implemented yet"})
}

func (wm *WebMaster) handleFileDelete(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "file delete is not implemented yet"})
}

func (wm *WebMaster) handleInstallAPK(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "apk install is not implemented yet"})
}
