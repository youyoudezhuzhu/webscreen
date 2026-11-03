package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"syscall"
	"webscreen/utils"
	"webscreen/webservice"
)

//go:embed public
var publicFS embed.FS

func main() {
	host := flag.String("host", "0.0.0.0", "host to bind the server to")
	port := flag.String("port", "8081", "server port")
	pin := flag.String("pin", "", "6-digit PIN for web access (default: a random PIN is generated on first run)")
	// local-root runs webscreen on the Android device itself (needs root):
	// no adb is used, the scrcpy server is started locally with app_process.
	localRoot := flag.Bool("local-root", false, "run on the device itself (root, no adb): the local Android device is streamed")
	// no-auth is the explicit opt-out of authentication. It used to be the
	// implicit default (empty PIN), which exposed full device control to every
	// host on the LAN without the operator ever choosing that.
	noAuth := flag.Bool("no-auth", false, "explicitly disable authentication (RISKY: anyone who can reach the port can control the device)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	logFile := flag.String("logfile", "", "append logs to this file with automatic rotation (default: stderr)")
	logMaxMB := flag.Int64("log-max-mb", 5, "maximum log file size in MiB before the oldest part is trimmed")
	// fnOS unified gateway (FN Connect remote access): listen on this Unix
	// socket and serve requests below /app/<appname> (the gateway does not
	// strip the prefix).
	gatewaySocket := flag.String("gateway-socket", os.Getenv("WEBScreen_GATEWAY_SOCKET"), "fnOS unified-gateway Unix socket path (empty: disabled)")
	gatewayPrefix := flag.String("gateway-prefix", envOr("WEBScreen_GATEWAY_PREFIX", "/app/webscreen"), "fnOS unified-gateway URL prefix")
	flag.Parse()

	// Long-running deployments (fnOS service, Android app) must not let the log
	// file grow forever; rotate in place so the server never has to reopen a fd.
	if *logFile != "" {
		maxBytes := *logMaxMB * 1024 * 1024
		w, err := utils.NewRotatingFileWriterSize(*logFile, maxBytes, maxBytes/5)
		if err != nil {
			log.Printf("Warning: cannot open log file %s: %v (logging to stderr)", *logFile, err)
		} else {
			log.SetOutput(w)
			defer w.Close()
		}
	}

	if *showVersion {
		fmt.Println(webservice.AppVersion)
		return
	}

	// The PIN may also come from the environment: passing it on the command line
	// makes it visible to every local `ps` reader.
	if *pin == "" {
		if envPin := os.Getenv("webscreen_pin"); envPin != "" {
			*pin = envPin
		}
	}

	if *pin != "" && *noAuth {
		log.Fatal("-pin and -no-auth are mutually exclusive")
	}
	if *pin != "" && !validPIN(*pin) {
		log.Fatal("PIN must be exactly 6 digits")
	}

	utils.SetLocalRootMode(*localRoot)
	if utils.IsLocalRootMode() {
		log.Println("On-device mode enabled: adb is not used, the local Android device will be streamed")
	}

	pub, _ := fs.Sub(publicFS, "public")
	webMaster := webservice.Default(pub)
	if *gatewaySocket != "" {
		webMaster.SetGateway(*gatewayPrefix, *gatewaySocket)
		log.Printf("fnOS unified gateway enabled: socket=%s prefix=%s", *gatewaySocket, *gatewayPrefix)
	}

	switch {
	case *pin != "":
		webMaster.SetPIN(*pin)
		// Persist so a restart keeps the PIN even when the packaging layer
		// stops passing -pin.
		if err := webservice.SavePIN(*pin); err != nil {
			log.Printf("Warning: cannot persist PIN: %v", err)
		}
	case *noAuth:
		webMaster.SetPIN("")
		log.Println("WARNING: authentication is disabled (-no-auth). Anyone who can reach this port can view and control the device.")
		log.Println("WARNING: set a PIN from 设置 → 安全 as soon as possible.")
	default:
		generated, isNew := webservice.LoadOrCreatePIN()
		webMaster.SetPIN(generated)
		if isNew {
			log.Printf("================================================================")
			log.Printf(" First run: generated PIN %s (stored in %s)", generated, webservice.PINFile())
			log.Printf(" Open http://<this-host>:%s and enter the PIN to unlock.", *port)
			log.Printf(" Change it later in 设置 → 安全 (or delete the file to regenerate).")
			log.Printf("================================================================")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- webMaster.Serve(*host, *port) }()

	select {
	case <-ctx.Done():
		log.Println("Gracefully closing")
	case err := <-errCh:
		if err != nil {
			log.Printf("Server stopped with error: %v", err)
		}
	}
	webMaster.Close()
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func validPIN(pin string) bool {
	if len(pin) != 6 {
		return false
	}
	for _, ch := range pin {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}
