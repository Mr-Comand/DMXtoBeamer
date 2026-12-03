//go:build ndi

package ndi

import (
	"fmt"
	"log"
	"sync"
	"time"
	"unsafe"

	rl "github.com/gen2brain/raylib-go/raylib"
)

// Manager owns the NDI sender lifecycle and receives finished frames from the
// render loop. It is created once and lives for the whole program.
type Manager struct {
	lib     *Library
	sender  *Sender
	name    string
	groups  string
	mu      sync.Mutex
	started bool

	// Requested NDI output resolution. Zero means use the source resolution.
	outW int32
	outH int32

	// Worker-owned state.
	curW int32
	curH int32

	jobs      chan *rl.Image
	available chan struct{}
	done      chan struct{}

	nextCapture time.Time

	// FPS bookkeeping for NDI frame metadata.
	fpsN int32
	fpsD int32

	lastLog time.Time
	frames  uint64
}

// NewManager returns a manager without a live sender yet.
func NewManager(name, groups string) *Manager {
	return &Manager{
		name:   name,
		groups: groups,
	}
}

// Enable creates the NDI sender once the initial resolution is known.
func (m *Manager) Enable(w, h int32, fps int32, outW, outH int32) error {
	if m == nil {
		return fmt.Errorf("ndi manager is nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.started {
		return nil
	}

	m.outW = outW
	m.outH = outH

	lib, err := Load()
	if err != nil {
		return err
	}

	m.lib = lib
	m.fpsN, m.fpsD = fpsToFraction(fps)

	sender, err := lib.NewSender(m.name, m.groups)
	if err != nil {
		return err
	}

	m.sender = sender
	m.startWorker()
	m.started = true

	if m.outW > 0 && m.outH > 0 {
		log.Printf(
			"NDI\u00ae sender created: %q (window %dx%d, output %dx%d @ %d fps)",
			sender.Name(), w, h, m.outW, m.outH, fps,
		)
	} else {
		log.Printf(
			"NDI\u00ae sender created: %q (%dx%d @ %d fps)",
			sender.Name(), w, h, fps,
		)
	}

	return nil
}

// Enabled reports whether the sender is live.
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	return m.started
}

// Shutdown stops the worker, flushes pending asynchronous sends and destroys
// the sender. Call this before destroying the Raylib window or GL context.
func (m *Manager) Shutdown() {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.started {
		return
	}

	m.started = false

	if m.jobs != nil {
		close(m.jobs)
		<-m.done

		m.jobs = nil
		m.available = nil
		m.done = nil
	}

	if m.sender != nil {
		// Close flushes the pending asynchronous NDI frame.
		m.sender.Close()
		m.sender = nil
	}

	m.curW = 0
	m.curH = 0

	Shutdown()
}

func (m *Manager) startWorker() {
	m.jobs = make(chan *rl.Image, 1)
	m.available = make(chan struct{}, 1)
	m.available <- struct{}{}
	m.done = make(chan struct{})

	m.nextCapture = time.Time{}

	go func() {
		defer close(m.done)

		for img := range m.jobs {
			m.sendFrame(img)
			m.available <- struct{}{}
		}
	}()
}

// PushFrameBGRA captures the current framebuffer.
//
// Must run on the GL thread. Frames are skipped when the worker is busy.
// The current implementation still uses Raylib's synchronous screen readback;
// asynchronous PBO readback is a separate optimization.
func (m *Manager) PushFrameBGRA() {
	m.captureFrame(time.Now(), rl.LoadImageFromScreen)
}

func (m *Manager) captureFrame(now time.Time, capture func() *rl.Image) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.started || now.Before(m.nextCapture) {
		return
	}

	select {
	case <-m.available:
	default:
		return
	}

	img := capture()

	if img == nil || img.Data == nil || img.Width <= 0 || img.Height <= 0 {
		if img != nil && img.Data != nil {
			rl.UnloadImage(img)
		}

		m.available <- struct{}{}
		return
	}

	m.nextCapture = now.Add(
		time.Second * time.Duration(m.fpsD) / time.Duration(m.fpsN),
	)

	m.jobs <- img
}

// sendFrame resizes and sends the image as RGBA.
//
// The image data is copied into a Go-owned buffer because Raylib allocates
// image memory outside the Go runtime. SendVideoAsync pins the Go buffer until
// NDI has finished using it.
func (m *Manager) sendFrame(img *rl.Image) {
	defer rl.UnloadImage(img)

	width := img.Width
	height := img.Height
	stride := width * 4

	dataSize := int(width) * int(height) * 4
	if dataSize <= 0 {
		return
	}

	// Copy Raylib's native image memory into Go-owned memory.
	pixels := make([]byte, dataSize)
	copy(pixels, unsafe.Slice((*byte)(img.Data), dataSize))

	// Send RGBA directly. No CPU-side UYVY conversion.
	m.sender.SendVideoAsync(
    width,
    height,
    FourCCTypeRGBA,
    stride,
    m.fpsN,
    m.fpsD,
    pixels,
); err != nil {
		log.Printf("NDI\u00ae: asynchronous video send failed: %v", err)
		return
	}

	m.frames++

	now := time.Now()
	if m.lastLog.IsZero() {
		m.lastLog = now
	} else if now.Sub(m.lastLog) > 30*time.Second {
		log.Printf(
			"NDI\u00ae: %d frames sent, %d receivers connected (%s)",
			m.frames,
			m.sender.ConnectionCount(),
			m.sender.Name(),
		)
		m.lastLog = now
	}
}

// fpsToFraction converts an integer FPS to an N/D fraction.
func fpsToFraction(fps int32) (int32, int32) {
	if fps <= 0 {
		return 60000, 1001
	}

	switch fps {
	case 24:
		return 24000, 1001
	case 30:
		return 30000, 1001
	case 60:
		return 60000, 1001
	case 120:
		return 120000, 1001
	default:
		return fps, 1
	}
}
