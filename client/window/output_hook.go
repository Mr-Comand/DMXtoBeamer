// NDI\u00ae is a registered trademark of Vizrt NDI AB, https://ndi.video/
//
//go:build ndi

package window

import (
	"log"
	"os"

	rl "github.com/gen2brain/raylib-go/raylib"
	"technikflg.com/dmxToProjector/config"
	"technikflg.com/dmxToProjector/ndi"
)

// This file is compiled only in builds that include NDI support (build tag
// `ndi`). Builds without the tag use output_hook_noop.go instead.

// outputManager is the process-wide streaming output manager. It is created
// by InitOutput when --ndi or --ndi-only is active.
var outputManager *ndi.Manager

// outputOnlyMode records headless mode (no visible window).
var outputOnlyMode bool

// outputTargetW/outputTargetH is the requested streaming output resolution.
// A value of 0 means the window render resolution.
var (
	outputTargetW int32
	outputTargetH int32
)

// outputFirstFrameLogged makes the one-time startup log fire once.
var outputFirstFrameLogged bool

// InitOutput prepares the streaming output. Call before InitWindowEx.
// outW/outH is the output resolution (0 = window render resolution).
func InitOutput(name, groups string, onlyMode bool, outW, outH int32) {
	outputOnlyMode = onlyMode
	outputTargetW = outW
	outputTargetH = outH
	outputManager = ndi.NewManager(name, groups)
}

// OutputManager returns the manager (nil when output is inactive).
func OutputManager() *ndi.Manager {
	return outputManager
}

// enableOutput creates the streaming sender once the render resolution is
// known. Call this from the render path after the GL context is initialized.
func enableOutput(w, h int32) {
	if outputManager == nil || outputManager.Enabled() {
		return
	}

	fps := int32(60)
	if cfg := config.Cfg; cfg != nil && cfg.Window.MaxFPS > 0 {
		fps = cfg.Window.MaxFPS
	}

	if err := outputManager.Enable(w, h, fps, outputTargetW, outputTargetH); err != nil {
		log.Printf("NDI\u00ae output disabled: %v", err)
		outputManager = nil
	}
}

// pushOutputFrame captures the current rendered frame and submits it to NDI.
//
// IMPORTANT:
// Call this after all drawing commands, but BEFORE rl.EndDrawing().
// This must run on the GL context-owning thread.
//
// The Manager should perform the asynchronous PBO readback and hand completed
// frames to its NDI worker. Do not perform a blocking GPU readback here.
func pushOutputFrame() {
	if outputManager == nil {
		return
	}

	outputManager.PushFrameBGRA()

	if !outputFirstFrameLogged {
		outputFirstFrameLogged = true
		log.Println(
			"NDI\u00ae: first frame submitted \u2014 the source should now appear in NDI receivers. " +
				"If no receiver connects: mDNS discovery uses UDP port 5353 (allow it in the firewall) " +
				"or connect to the sender by IP address.",
		)
	}
}

// ShutdownOutput closes the streaming sender and tears down the NDI library.
// The Manager must flush pending asynchronous sends before releasing buffers.
func ShutdownOutput() {
	if outputManager != nil {
		outputManager.Shutdown()
		outputManager = nil
	}

	outputFirstFrameLogged = false
}

// InitWindowHidden prepares rendering without showing a window, for headless
// --ndi-only mode. A hidden GL window still requires a display connection.
func InitWindowHidden(windowName string, width, height int32) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		log.Println("--ndi-only: No display available (DISPLAY/WAYLAND_DISPLAY unset); a hidden GL window still needs a display server.")
		log.Println("--ndi-only: Run the client on a machine with a running X11/Wayland session.")
	}

	WindowWidth = int(width)
	WindowHeight = int(height)

	maxFPS := int32(60)
	vsync := false

	if cfg := config.Cfg; cfg != nil {
		if cfg.Window.MaxFPS > 0 {
			maxFPS = cfg.Window.MaxFPS
		}
		vsync = cfg.Window.Vsync
	}

	rl.SetConfigFlags(rl.FlagWindowHidden)
	rl.InitWindow(width, height, windowName+" Animation Client (NDI)")

	if !rl.IsWindowReady() {
		log.Println("--ndi-only: Failed to initialize the rendering window \u2014 cannot run headless.")
		return
	}

	initWindowCommon(maxFPS, vsync, width, height)
}

// isWindowHiddenMode reports whether headless streaming mode is active.
func isWindowHiddenMode() bool {
	return outputOnlyMode
}
