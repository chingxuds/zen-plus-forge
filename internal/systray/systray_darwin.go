//go:build darwin

package systray

/*
	macOS backend for the zen-forge menu-bar icon.

	This file contains code derived from the systray project
	(https://github.com/getlantern/systray), licensed under the Apache License.
	See COPYING.md in the root directory of this project.

	Unlike the getlantern upstream, this backend does NOT call [NSApp run] and
	does NOT replace the NSApplication delegate. Wails already owns the app
	event loop and its AppDelegate; we only install an additional NSStatusItem
	and register for the NSApplicationDidHideNotification that Wails emits when
	it hides the window on close. This is what lets us switch the app to the
	accessory activation policy (no Dock icon) after the window is closed.
*/

/*
#cgo darwin CFLAGS: -DDARWIN -x objective-c -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework WebKit

#include "systray.h"
*/
import "C"

import (
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"unsafe"
)

var (
	systrayReady  func()
	systrayExit   func()
	menuItems     = make(map[uint32]*menuItem)
	menuItemsLock sync.RWMutex

	currentID = uint32(0)
	quitOnce  sync.Once
)

// menuItem tracks a menu entry shown in the macOS status-bar menu.
type menuItem struct {
	ClickedCh chan struct{}

	id          uint32
	title       string
	tooltip     string
	disabled    bool
	checked     bool
	isCheckable bool
	parent      *menuItem
}

func (item *menuItem) String() string {
	if item.parent == nil {
		return fmt.Sprintf("MenuItem[%d, %q]", item.id, item.title)
	}
	return fmt.Sprintf("MenuItem[%d, parent %d, %q]", item.id, item.parent.id, item.title)
}

func newMenuItem(title string, tooltip string, parent *menuItem) *menuItem {
	return &menuItem{
		ClickedCh:   make(chan struct{}),
		id:          atomic.AddUint32(&currentID, 1),
		title:       title,
		tooltip:     tooltip,
		disabled:    false,
		checked:     false,
		isCheckable: false,
		parent:      parent,
	}
}

func (item *menuItem) parentID() uint32 {
	if item.parent == nil {
		return 0
	}
	return item.parent.id
}

// register installs the callbacks and asks the Objective-C backend to create
// the status item. It does not start a run loop: Wails drives NSApplication.
// NSStatusItem creation is dispatched to the main queue on the C side, so it
// is safe to call this from a goroutine.
func register(onReady func(), onExit func()) {
	if onReady == nil {
		systrayReady = func() {}
	} else {
		readyCh := make(chan struct{})
		go func() {
			<-readyCh
			onReady()
		}()
		systrayReady = func() { close(readyCh) }
	}
	if onExit == nil {
		onExit = func() {}
	}
	systrayExit = onExit

	registerSystray()
}

// registerSystray / nativeLoop are thin Go wrappers over the Objective-C
// backend. registerSystrayOnMainThread ensures NSStatusItem/NSWindow are
// created on the main queue; nativeLoop is a no-op because Wails owns the
// event loop.
func registerSystray() { C.registerSystrayOnMainThread() }
func nativeLoop()      {} //nolint:revive // API symmetry; Wails drives NSApplication

// run is kept for API symmetry with the other platforms. On macOS it uses the
// register semantics (Wails owns the event loop).
func run(onReady func(), onExit func()) {
	register(onReady, onExit)
}

func systrayMenuItemSelected(id uint32) {
	menuItemsLock.RLock()
	item, ok := menuItems[id]
	menuItemsLock.RUnlock()
	if !ok {
		log.Printf("no menu item with ID %v", id)
		return
	}
	select {
	case item.ClickedCh <- struct{}{}:
	default:
	}
}

func (item *menuItem) update() {
	menuItemsLock.Lock()
	menuItems[item.id] = item
	menuItemsLock.Unlock()
	addOrUpdateMenuItem(item)
}

// SetTitle sets the text shown on the menu item.
func (item *menuItem) SetTitle(title string) {
	item.title = title
	item.update()
}

// SetTooltip sets the tooltip shown when hovering the menu item.
func (item *menuItem) SetTooltip(tooltip string) {
	item.tooltip = tooltip
	item.update()
}

// Disabled reports whether the menu item is disabled.
func (item *menuItem) Disabled() bool { return item.disabled }

// Enable enables the menu item.
func (item *menuItem) Enable() {
	item.disabled = false
	item.update()
}

// Disable disables the menu item.
func (item *menuItem) Disable() {
	item.disabled = true
	item.update()
}

// Hide hides the menu item.
func (item *menuItem) Hide() { hideMenuItem(item) }

// Show shows a previously hidden menu item.
func (item *menuItem) Show() { showMenuItem(item) }

// Checked reports whether the menu item carries a check mark.
func (item *menuItem) Checked() bool { return item.checked }

// Check marks the menu item.
func (item *menuItem) Check() {
	item.checked = true
	item.update()
}

// Uncheck removes the check mark from the menu item.
func (item *menuItem) Uncheck() {
	item.checked = false
	item.update()
}

func addOrUpdateMenuItem(item *menuItem) {
	var disabled, checked, checkable C.short
	if item.disabled {
		disabled = 1
	}
	if item.checked {
		checked = 1
	}
	if item.isCheckable {
		checkable = 1
	}
	title := C.CString(item.title)
	tooltip := C.CString(item.tooltip)
	C.add_or_update_menu_item(
		C.int(item.id),
		C.int(item.parentID()),
		title,
		tooltip,
		disabled,
		checked,
		checkable,
	)
}

func addMenuItem(title string, tooltip string) *menuItem {
	item := newMenuItem(title, tooltip, nil)
	item.update()
	return item
}

func (item *menuItem) AddSubMenuItem(title string, tooltip string) *menuItem {
	child := newMenuItem(title, tooltip, item)
	child.update()
	return child
}

func addSeparator() {
	id := atomic.AddUint32(&currentID, 1)
	C.add_separator(C.int(id))
}

func hideMenuItem(item *menuItem) {
	C.hide_menu_item(C.int(item.id))
}

func showMenuItem(item *menuItem) {
	C.show_menu_item(C.int(item.id))
}

func setIcon(iconBytes []byte) {
	if len(iconBytes) == 0 {
		return
	}
	cstr := (*C.char)(unsafe.Pointer(&iconBytes[0]))
	C.setIcon(cstr, C.int(len(iconBytes)), false)
}

// SetTemplateIcon renders the icon as a macOS template image (inverted to
// match the menu bar appearance).
func SetTemplateIcon(templateIconBytes []byte, _ []byte) {
	if len(templateIconBytes) == 0 {
		return
	}
	cstr := (*C.char)(unsafe.Pointer(&templateIconBytes[0]))
	C.setIcon(cstr, C.int(len(templateIconBytes)), true)
}

func setTooltip(tooltip string) {
	C.setTooltip(C.CString(tooltip))
}

func setTitle(title string) {
	C.setTitle(C.CString(title))
}

func quit() {
	quitOnce.Do(func() { C.quit() })
}

// setAccessory toggles the app between Regular (Dock icon + main menu) and
// Accessory (menu-bar icon only). Called when the window is closed/opened.
func setAccessory(accessory bool) {
	C.setActivationPolicyAccessory(C.bool(accessory))
}

//export systray_ready
func systray_ready() {
	if systrayReady != nil {
		systrayReady()
	}
}

//export systray_on_exit
func systray_on_exit() {
	if systrayExit != nil {
		systrayExit()
	}
}

//export systray_menu_item_selected
func systray_menu_item_selected(id C.int) {
	systrayMenuItemSelected(uint32(id))
}
