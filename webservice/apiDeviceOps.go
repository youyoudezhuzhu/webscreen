package webservice

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// registerDeviceOpsRoutes wires the Android device-operation endpoints
// (返回/主页/多任务/电源/锁屏/音量/静音/旋转/截图/录屏).
//
// OWNERSHIP: this file is implemented by the device-operations work stream.
// The route table lives here so webmaster.go only has to call one function and
// the two work streams never edit the same file.
func (wm *WebMaster) registerDeviceOpsRoutes(api *gin.RouterGroup) {
	ops := api.Group("/device/ops")
	{
		ops.POST("/key", wm.handleDeviceKey)
		ops.POST("/rotate", wm.handleDeviceRotate)
		ops.POST("/volume", wm.handleDeviceVolume)
		ops.POST("/screenshot", wm.handleDeviceScreenshot)
		ops.POST("/screen-state", wm.handleScreenOnOff)
		ops.GET("/info", wm.handleDeviceInfo)
	}
}

// handleDeviceKey is a placeholder until the device-operations work stream
// lands; it answers a well-formed JSON error rather than a panic.
func (wm *WebMaster) handleDeviceKey(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "device key operations are not implemented yet"})
}

func (wm *WebMaster) handleDeviceRotate(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "device rotate is not implemented yet"})
}

func (wm *WebMaster) handleDeviceVolume(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "device volume is not implemented yet"})
}

func (wm *WebMaster) handleDeviceScreenshot(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "device screenshot is not implemented yet"})
}

func (wm *WebMaster) handleScreenOnOff(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "screen state is not implemented yet"})
}

func (wm *WebMaster) handleDeviceInfo(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "device info is not implemented yet"})
}
