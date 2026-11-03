package scrcpy

import (
	"context"
	"embed"
	"webscreen/sdriver"
	"webscreen/utils"
)

const (
	// SCRCPY_SERVER_LOCAL_PATH  = "/tmp/scrcpy-server"
	SCRCPY_SERVER_ANDROID_DST = "/data/local/tmp/scrcpy-server"
	SCRCPY_PROXY_PORT_DEFAULT = "27183"
	// ⚠️ scrcpy server 会强制校验客户端版本（server 端 Options.java 里比对
	// BuildConfig.VERSION_NAME），本常量必须与内嵌 jar 的版本**精确一致**，
	// 否则 server 会以 "The server version (X) does not match the client (Y)"
	// 直接拒绝启动 —— 表现为所有串流全部失败。换 jar 时务必同步修改此处与
	// SCRCPY_EMBED_PATH（含下面的 //go:embed 路径）。
	SCRCPY_VERSION    = "5.0.1"
	SCRCPY_EMBED_PATH = "bin/scrcpy-server-v5.0.1"
)

//go:embed bin/scrcpy-server-v5.0.1
var scrcpyServerData embed.FS

// Receive an optional params
func ConfigDescription(opt string) []sdriver.ConfigParamDescription {
	deviceID := opt
	var encoderList []string
	// var appList []string
	if utils.IsLocalRootMode() {
		// On the device itself the encoders are read from the local codec
		// configuration files instead of `adb shell grep`.
		encoderList = LocalVideoEncoderList()
	} else if deviceID != "" {
		adbClient := NewADBClient(deviceID, "", context.Background())
		encoderList = adbClient.SupportedVideoEncoderList()
		// appList = adbClient.AppList("3")
		// encoderListStr = strings.Join(encoderList, ",")
		// appListStr = strings.Join(appList, ",")
		adbClient.Stop()
	} else {
		encoderList = []string{}
		// appList = []string{}
	}

	return []sdriver.ConfigParamDescription{
		{
			Name:        "audio",
			Type:        "boolean",
			Required:    true,
			Default:     true,
			Badge:       true,
			Description: "enable audio stream",
		},
		{
			Name:        "control",
			Type:        "boolean",
			Required:    true,
			Default:     true,
			Badge:       true,
			Description: "enable control stream",
		},
		{
			Name:        "video_codec",
			Type:        "string",
			Required:    true,
			Default:     "h264",
			Options:     []string{"h264", "h265"},
			Badge:       true,
			Description: "video codec to use",
		},
		{
			Name:        "video_encoder",
			Type:        "string",
			Required:    false,
			Badge:       true,
			Options:     encoderList,
			Description: "video encoder to use, e.g. 'omx' for hardware encoding on Raspberry Pi",
		},
		{
			Name:        "video_bit_rate",
			Type:        "string",
			Required:    true,
			Default:     "8M",
			Badge:       true,
			Description: "video bit rate in bits per second, e.g. 20M for 20,000,000 bps",
		},
		{
			Name:        "video_codec_options",
			Type:        "string",
			Required:    false,
			Description: "additional options for the video codec, e.g. 'profile=1' for h264",
		},
		{
			Name:        "max_size",
			Type:        "integer",
			Required:    false,
			Description: "maximum video dimension (width or height) in pixels, e.g. 1920",
		},
		{
			Name:        "max_fps",
			Type:        "integer",
			Required:    false,
			Description: "maximum video frames per second, e.g. 60",
		},

		{
			Name:        "new_display",
			Type:        "boolean",
			Required:    false,
			Default:     false,
			Description: "whether to create a new virtual display for the session (Android 10+)",
		},
		{
			Name:        "resolution",
			Type:        "string",
			Required:    false,
			Description: "new display resolution, e.g. 1920x1080 (empty = main display size)",
		},
		{
			Name:        "new_display_dpi",
			Type:        "integer",
			Required:    false,
			Default:     420,
			Description: "DPI of the new virtual display (scrcpy default is 160; 420 keeps phone-like density)",
		},
		{
			Name:        "start_app",
			Type:        "string",
			Required:    false,
			Description: "package (or package/activity) to launch in the virtual display, e.g. com.android.settings",
		},
		{
			Name:        "flex_display",
			Type:        "boolean",
			Required:    false,
			Default:     false,
			Description: "resize the virtual display to follow the browser window (experimental)",
		},
		{
			Name:        "keep_active",
			Type:        "boolean",
			Required:    false,
			Default:     false,
			Description: "keep the device active while a virtual display session runs",
		},
		{
			Name:        "vd_system_decorations",
			Type:        "boolean",
			Required:    false,
			Default:     true,
			Description: "show system decorations (status/navigation bars) in the virtual display",
		},
		{
			Name:        "capture_mode",
			Type:        "string",
			Required:    false,
			Default:     "auto",
			Options:     []string{"auto", "standard", "root"},
			Badge:       true,
			Description: "screen capture mode: auto (default: use root when the device supports it, otherwise standard) | standard (scrcpy as shell) | root (forced secure capture, needs ADB root; UHID disabled)",
		},
		{
			Name:        "no_video_codec_options",
			Type:        "boolean",
			Required:    false,
			Default:     false,
			Description: "If you face issues with video streaming, you can try to enable this to remove video_codec_options options",
		},
	}
}
