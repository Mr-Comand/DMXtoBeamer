//go:build ndi

// Package ndi provides NDI\u00ae video output for the client without linking or
// bundling the NDI SDK. The NDI runtime is loaded dynamically at runtime.
//
// NDI\u00ae is a registered trademark of Vizrt NDI AB.
package ndi

import (
	"fmt"
	"log"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// init prints the NDI startup notice for builds with NDI support.
func init() {
	log.Println("This build includes NDI\u00ae support. NDI\u00ae is a registered trademark of Vizrt NDI AB \u2014 https://ndi.video/. " +
		"The NDI runtime is not bundled with this application and must be installed separately (https://ndi.video/tools/).")
}

// FourCC values from Processing.NDI.Structs.h.
const (
	FourCCTypeUYVY = 0x59565955 // UYVY, 4:2:2
	FourCCTypeBGRA = 0x41524742 // BGRA, 8-bit
	FourCCTypeBGRX = 0x58524742 // BGRX, 8-bit
	FourCCTypeRGBA = 0x41424752 // RGBA, 8-bit
)

// Frame format types.
const (
	FrameFormatTypeProgressive = 1
)

// entryPoints holds the NDI entry points.
type entryPoints struct {
	initialize        func() bool
	destroy           func()
	sendCreate        func(pCreate *sendCreateT) unsafe.Pointer
	sendDestroy       func(instance unsafe.Pointer)
	sendVideoV2       func(instance unsafe.Pointer, frame *videoFrameV2T)
	sendVideoAsync    func(instance unsafe.Pointer, frame *videoFrameV2T)
	sendNoConnections func(instance unsafe.Pointer, timeoutMs uint32) int32
}

// videoFrameV2T mirrors NDIlib_video_frame_v2_t.
type videoFrameV2T struct {
	xres               int32
	yres               int32
	FourCC             int32
	frameRateN         int32
	frameRateD         int32
	pictureAspectRatio float32
	frameFormatType    int32
	timecode           int64
	data               unsafe.Pointer
	lineStrideInBytes  int32
	metadata           *byte
	reserved           uint32
	timestamp          int64
}

// sendCreateT mirrors NDIlib_send_create_t.
type sendCreateT struct {
	ndiName    *byte
	groups     *byte
	clockVideo bool
	clockAudio bool
}

// Library holds the loaded NDI runtime.
type Library struct {
	sym entryPoints
}

var (
	libOnce sync.Once
	loaded  *Library
	loadErr error
)

// Load locates and initializes the NDI runtime.
// The result is cached and safe to request multiple times.
func Load() (*Library, error) {
	libOnce.Do(func() {
		lib, err := loadLibrary()
		if err != nil {
			loadErr = err
			return
		}

		if !lib.sym.initialize() {
			loadErr = fmt.Errorf("NDIlib_initialize failed")
			return
		}

		loaded = lib
	})

	return loaded, loadErr
}

// Shutdown destroys the NDI library context.
func Shutdown() {
	if loaded != nil {
		loaded.sym.destroy()
		loaded = nil
		loadErr = nil
		libOnce = sync.Once{}
	}
}

// loadLibrary tries each platform-specific library name.
func loadLibrary() (*Library, error) {
	var lastErr error

	for _, name := range libraryNames {
		h, err := openLibrary(name)
		if err != nil {
			lastErr = err
			continue
		}

		lib, err := bindLibrary(h)
		if err == nil {
			return lib, nil
		}

		lastErr = err
	}

	return nil, fmt.Errorf(
		"NDI runtime library not found (tried %v): %w; install it from https://ndi.video/tools/",
		libraryNames,
		lastErr,
	)
}

// bindLibrary resolves the NDI entry points.
func bindLibrary(h uintptr) (*Library, error) {
	lib := &Library{}

	purego.RegisterLibFunc(&lib.sym.initialize, h, "NDIlib_initialize")
	purego.RegisterLibFunc(&lib.sym.destroy, h, "NDIlib_destroy")
	purego.RegisterLibFunc(&lib.sym.sendCreate, h, "NDIlib_send_create")
	purego.RegisterLibFunc(&lib.sym.sendDestroy, h, "NDIlib_send_destroy")
	purego.RegisterLibFunc(&lib.sym.sendVideoV2, h, "NDIlib_send_send_video_v2")
	purego.RegisterLibFunc(&lib.sym.sendVideoAsync, h, "NDIlib_send_send_video_async_v2")
	purego.RegisterLibFunc(&lib.sym.sendNoConnections, h, "NDIlib_send_get_no_connections")

	return lib, nil
}

// Sender is a live NDI sending instance.
//
// All sender operations are serialized using mu.
// pendingPin and pendingPixels keep the last asynchronous frame alive
// until NDI has finished using it.
type Sender struct {
	mu sync.Mutex

	instance unsafe.Pointer
	sym      entryPoints
	name     string

	pendingPin    *runtime.Pinner
	pendingPixels []byte
}

// NewSender creates an NDI sender. groups may be empty.
func (l *Library) NewSender(name, groups string) (*Sender, error) {
	if l == nil {
		return nil, fmt.Errorf("NDI not loaded")
	}

	sc := sendCreateT{
		ndiName:    cstr(name),
		clockVideo: true,
	}

	if groups != "" {
		sc.groups = cstr(groups)
	}

	inst := l.sym.sendCreate(&sc)

	runtime.KeepAlive(&sc)

	if inst == nil {
		return nil, fmt.Errorf("NDIlib_send_create failed for %q", name)
	}

	return &Sender{
		instance: inst,
		sym:      l.sym,
		name:     name,
	}, nil
}

// Name returns the NDI source name.
func (s *Sender) Name() string {
	if s == nil {
		return ""
	}

	return s.name
}

// SendVideo submits a frame synchronously.
//
// NDI has finished using the supplied pixel buffer when this function
// returns. It also synchronizes any previously submitted asynchronous frame.
func (s *Sender) SendVideo(
	xres, yres, fourCC, lineStride int32,
	frameRateN, frameRateD int32,
	data unsafe.Pointer,
) {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.instance == nil {
		return
	}

	frame := videoFrameV2T{
		xres:              xres,
		yres:              yres,
		FourCC:            fourCC,
		frameRateN:        frameRateN,
		frameRateD:        frameRateD,
		frameFormatType:   FrameFormatTypeProgressive,
		timecode:          0,
		data:              data,
		lineStrideInBytes: lineStride,
	}

	s.sym.sendVideoV2(s.instance, &frame)

	// The synchronous send has synchronized the previous async send.
	s.releasePendingFrame()
}

// SendVideoAsync submits a frame asynchronously.
//
// pixels must contain at least lineStride*yres bytes.
//
// NDI retains access to pixels after this function returns. The buffer
// remains pinned until the next asynchronous or synchronous send, or
// until FlushVideoAsync or Close is called.
//
// Do not modify pixels after submitting them.
func (s *Sender) SendVideoAsync(
	xres, yres, fourCC, lineStride int32,
	frameRateN, frameRateD int32,
	pixels []byte,
) error {
	if s == nil {
		return fmt.Errorf("NDI sender is nil")
	}

	if xres <= 0 || yres <= 0 || lineStride <= 0 {
		return fmt.Errorf("invalid NDI frame dimensions or stride")
	}

	required := int64(lineStride) * int64(yres)

	if required > int64(len(pixels)) {
		return fmt.Errorf(
			"NDI frame buffer too small: need %d bytes, have %d",
			required,
			len(pixels),
		)
	}

	if len(pixels) == 0 {
		return fmt.Errorf("NDI frame buffer is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.instance == nil {
		return fmt.Errorf("NDI sender is closed")
	}

	// Pin the new buffer before passing its pointer to NDI.
	newPin := &runtime.Pinner{}
	newPin.Pin(&pixels[0])

	frame := videoFrameV2T{
		xres:              xres,
		yres:              yres,
		FourCC:            fourCC,
		frameRateN:        frameRateN,
		frameRateD:        frameRateD,
		frameFormatType:   FrameFormatTypeProgressive,
		timecode:          0,
		data:              unsafe.Pointer(&pixels[0]),
		lineStrideInBytes: lineStride,
	}

	// NDI synchronizes the previous async frame during this call.
	// It then schedules the new frame asynchronously.
	s.sym.sendVideoAsync(s.instance, &frame)

	runtime.KeepAlive(pixels)

	// The previous buffer is now safe to release.
	s.releasePendingFrame()

	// Keep the new buffer pinned until the next synchronization.
	s.pendingPin = newPin
	s.pendingPixels = pixels

	return nil
}

// FlushVideoAsync waits until NDI has finished using the last
// asynchronously submitted frame.
func (s *Sender) FlushVideoAsync() {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.instance == nil {
		return
	}

	if s.pendingPin == nil {
		return
	}

	// A NULL frame synchronizes all outstanding asynchronous sends.
	s.sym.sendVideoAsync(s.instance, nil)

	s.releasePendingFrame()
}

// releasePendingFrame releases the previously submitted pixel buffer.
//
// The caller must hold s.mu.
func (s *Sender) releasePendingFrame() {
	if s.pendingPin != nil {
		s.pendingPin.Unpin()
		s.pendingPin = nil
	}

	s.pendingPixels = nil
}

// ConnectionCount returns the number of connected receivers.
func (s *Sender) ConnectionCount() int {
	if s == nil {
		return 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.instance == nil {
		return 0
	}

	return int(s.sym.sendNoConnections(s.instance, 0))
}

// Close synchronizes outstanding frames and destroys the sender.
func (s *Sender) Close() {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.instance == nil {
		return
	}

	// Finish all asynchronous sends before releasing their buffers.
	if s.pendingPin != nil {
		s.sym.sendVideoAsync(s.instance, nil)
		s.releasePendingFrame()
	}

	s.sym.sendDestroy(s.instance)
	s.instance = nil
}

// cstr allocates a NUL-terminated string.
func cstr(s string) *byte {
	b := append([]byte(s), 0)
	return &b[0]
}
