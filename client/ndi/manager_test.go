//go:build ndi

package ndi

import (
	"testing"
	"time"
	"unsafe"

	rl "github.com/gen2brain/raylib-go/raylib"
)

func waitForWorker(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("NDI worker timed out")
	}
}

func TestCaptureSkipsBusySenderAndShutdownWaits(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	destroyed := make(chan struct{})
	m := NewManager("test", "")
	m.fpsN, m.fpsD = 60, 1
	m.sender = &Sender{instance: unsafe.Pointer(new(byte)), sym: entryPoints{
		sendVideoV2: func(_ unsafe.Pointer, frame *videoFrameV2T) {
			close(entered)
			<-release
			// The image/buffer must remain valid until the send returns.
			if frame.xres != 2 || frame.yres != 2 || frame.data == nil {
				t.Error("invalid frame")
			}
		},
		sendDestroy: func(_ unsafe.Pointer) { close(destroyed) },
	}}
	m.startWorker()
	m.started = true
	defer m.Shutdown()
	defer close(release)

	captures := 0
	capture := func() *rl.Image {
		captures++
		return rl.GenImageColor(2, 2, rl.Red)
	}
	now := time.Now()
	m.captureFrame(now, capture)
	waitForWorker(t, entered)
	for i := 1; i <= 100; i++ {
		m.captureFrame(now.Add(time.Duration(i)*time.Second), capture)
	}
	if captures != 1 {
		t.Fatalf("busy sender caused %d readbacks, want 1", captures)
	}
	shutdownStarted := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		close(shutdownStarted)
		m.Shutdown()
		close(shutdownDone)
	}()
	waitForWorker(t, shutdownStarted)
	select {
	case <-destroyed:
		t.Fatal("sender destroyed during outstanding send")
	case <-time.After(20 * time.Millisecond):
	}
	// Release explicitly and leave the deferred close safe.
	release <- struct{}{}
	waitForWorker(t, shutdownDone)
	waitForWorker(t, destroyed)
	m.captureFrame(now.Add(time.Hour), func() *rl.Image {
		t.Fatal("captured after shutdown")
		return nil
	})
}

func TestCaptureCadenceAndWorkerResize(t *testing.T) {
	frames := make(chan videoFrameV2T, 2)
	m := NewManager("test", "")
	m.fpsN, m.fpsD = 60, 1
	m.outW, m.outH = 4, 3
	m.sender = &Sender{instance: unsafe.Pointer(new(byte)), sym: entryPoints{
		sendVideoV2: func(_ unsafe.Pointer, frame *videoFrameV2T) { frames <- *frame },
		sendDestroy: func(_ unsafe.Pointer) {},
	}}
	m.startWorker()
	m.started = true
	defer m.Shutdown()
	captures := 0
	capture := func() *rl.Image {
		captures++
		return rl.GenImageColor(2, 2, rl.Red)
	}
	now := time.Now()
	m.captureFrame(now, capture)
	select {
	case frame := <-frames:
		if frame.xres != 4 || frame.yres != 3 || frame.lineStrideInBytes != 8 {
			t.Fatalf("unexpected resized frame: %+v", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no frame sent")
	}
	waitForWorker(t, m.available)
	m.available <- struct{}{}
	m.captureFrame(now.Add(time.Millisecond), capture)
	if captures != 1 {
		t.Fatal("captured faster than stream FPS")
	}
	m.captureFrame(now.Add(time.Second), func() *rl.Image { return nil })
	m.captureFrame(now.Add(time.Second), capture)
	if captures != 2 {
		t.Fatal("failed capture did not release worker slot")
	}
}
