//go:build darwin

package hotkey

/*
#cgo LDFLAGS: -framework Carbon -framework CoreGraphics -framework CoreFoundation
#include <Carbon/Carbon.h>
#include <CoreFoundation/CoreFoundation.h>
#include <CoreGraphics/CoreGraphics.h>
#include <stdint.h>

extern void gokvmHotkeyCallback(void);

static OSStatus gokvm_hotkey_handler(EventHandlerCallRef next, EventRef event, void *userData) {
    (void)next;
    (void)event;
    (void)userData;
    gokvmHotkeyCallback();
    return noErr;
}

static EventHotKeyRef g_hotkey_ref = NULL;
static EventHandlerRef g_handler_ref = NULL;
static volatile int g_stop_loop = 0;

static OSStatus gokvm_register_hotkey(uint32_t keycode, uint32_t modifiers) {
    g_stop_loop = 0;
    EventTypeSpec eventType;
    eventType.eventClass = kEventClassKeyboard;
    eventType.eventKind = kEventHotKeyReleased;

    OSStatus err = InstallApplicationEventHandler(
        NewEventHandlerUPP(gokvm_hotkey_handler),
        1,
        &eventType,
        NULL,
        &g_handler_ref
    );
    if (err != noErr) {
        return err;
    }

    EventHotKeyID hkID;
    hkID.signature = 'GKVM';
    hkID.id = 1;

    err = RegisterEventHotKey(keycode, modifiers, hkID, GetApplicationEventTarget(), 0, &g_hotkey_ref);
    if (err != noErr) {
        RemoveEventHandler(g_handler_ref);
        g_handler_ref = NULL;
        return err;
    }
    return noErr;
}

static void gokvm_unregister_hotkey(void) {
    if (g_hotkey_ref) {
        UnregisterEventHotKey(g_hotkey_ref);
        g_hotkey_ref = NULL;
    }
    if (g_handler_ref) {
        RemoveEventHandler(g_handler_ref);
        g_handler_ref = NULL;
    }
}

static void gokvm_run_event_loop(void) {
    while (!g_stop_loop) {
        EventRef evt = NULL;
        OSStatus err = ReceiveNextEvent(0, NULL, 0.25, true, &evt);
        if (err == noErr && evt != NULL) {
            SendEventToEventTarget(evt, GetEventDispatcherTarget());
            ReleaseEvent(evt);
        }
    }
}

static void gokvm_stop_event_loop(void) {
    g_stop_loop = 1;
}

static uint64_t gokvm_current_modifiers(void) {
    CGEventFlags flags = CGEventSourceFlagsState(kCGEventSourceStateHIDSystemState);
    CGEventFlags mask = kCGEventFlagMaskCommand |
                        kCGEventFlagMaskControl |
                        kCGEventFlagMaskAlternate |
                        kCGEventFlagMaskShift;
    return (uint64_t)(flags & mask);
}
*/
import "C"

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"
)

var (
	cbMu sync.Mutex
	cbFn func()
)

//export gokvmHotkeyCallback
func gokvmHotkeyCallback() {
	cbMu.Lock()
	fn := cbFn
	cbMu.Unlock()
	if fn != nil {
		// Dispatch off the Carbon event loop thread so modifier polling and switching don't block Carbon.
		go fn()
	}
}

// WaitForModifiersRelease polls CGEventSourceFlagsState until all modifier keys
// are released or the timeout expires. Returns true if modifiers cleared cleanly.
func WaitForModifiersRelease(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if C.gokvm_current_modifiers() == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// Run registers spec as a macOS global hotkey (triggering on kEventHotKeyReleased)
// and blocks until ctx is canceled.
func Run(ctx context.Context, spec Spec, onTrigger func()) error {
	errCh := make(chan error, 1)
	doneCh := make(chan struct{})

	cbMu.Lock()
	cbFn = func() {
		// Wait briefly for held modifiers (if any) to clear before switching.
		WaitForModifiersRelease(500 * time.Millisecond)
		if onTrigger != nil {
			onTrigger()
		}
	}
	cbMu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		status := C.gokvm_register_hotkey(C.uint32_t(spec.KeyCode), C.uint32_t(spec.Modifiers))
		if status != 0 {
			errCh <- fmt.Errorf("hotkey: RegisterEventHotKey failed (OSStatus=%d)", int(status))
			return
		}
		errCh <- nil
		C.gokvm_run_event_loop()
		C.gokvm_unregister_hotkey()
	}()

	if err := <-errCh; err != nil {
		return err
	}

	<-ctx.Done()
	C.gokvm_stop_event_loop()
	<-doneCh

	cbMu.Lock()
	cbFn = nil
	cbMu.Unlock()
	return nil
}
