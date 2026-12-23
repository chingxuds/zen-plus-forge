package systray

// macOS implementation of the zen-forge menu-bar icon.
//
// The Wails window is configured with HideWindowOnClose, so closing the window
// hides the app (Wails calls [NSApp hide:nil]). The AppKit backend observes
// NSApplicationDidHideNotification and switches the app to the accessory
// activation policy, which removes the Dock icon while leaving the status-bar
// item. Clicking "Open" here switches back to regular policy, unhides the app
// and explicitly orders the main window front again.

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed logo.ico
var logoFS embed.FS

type Manager struct {
	logoBytes         []byte
	appName           string
	ctx               context.Context
	mu                sync.Mutex
	proxyActive       bool
	proxyStart        func()
	proxyStop         func()
	startStopMenuItem *menuItem
}

func NewManager(appName string, proxyStart func(), proxyStop func()) (*Manager, error) {
	if appName == "" {
		return nil, errors.New("appName is empty")
	}
	if proxyStart == nil {
		return nil, errors.New("proxyStart is nil")
	}
	if proxyStop == nil {
		return nil, errors.New("proxyStop is nil")
	}

	logoBytes, err := logoFS.ReadFile("logo.ico")
	if err != nil {
		return nil, fmt.Errorf("read logo from embed: %w", err)
	}

	return &Manager{
		logoBytes:  logoBytes,
		proxyStart: proxyStart,
		proxyStop:  proxyStop,
		appName:    appName,
	}, nil
}

func (m *Manager) Init(ctx context.Context) error {
	m.ctx = ctx
	// The Objective-C backend dispatches NSStatusItem creation to the main
	// queue, so this goroutine no longer creates AppKit UI off the main thread.
	go func() {
		run(m.onReady(ctx), nil)
	}()
	return nil
}

// Quit removes the status-bar icon on application shutdown.
func (m *Manager) Quit() {
	quit()
}

// openWindow restores the regular activation policy, unhides the app and
// explicitly shows the Wails main window.
//
// Ordering matters: a window cannot be made key while the process is in
// accessory mode. On macOS runtime.Show only calls [NSApp unhide] (Wails'
// ShowApplication); it does not call makeKeyAndOrderFront. A window started
// with -hidden or hidden by HideWindowOnClose therefore needs runtime.WindowShow
// as well, otherwise the Dock icon and application menu return but no window
// appears.
func (m *Manager) openWindow() {
	setAccessory(false)
	runtime.Show(m.ctx)
	runtime.WindowUnmaximise(m.ctx)
	runtime.WindowShow(m.ctx)
}

// OnProxyStarted should be called when the proxy gets started.
func (m *Manager) OnProxyStarted() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.proxyActive = true

	if m.startStopMenuItem == nil {
		log.Println("startStopMenuItem is nil")
		return
	}
	m.startStopMenuItem.SetTitle("Stop proxy")
	m.startStopMenuItem.SetTooltip("Stop proxy")
}

// OnProxyStopped should be called when the proxy gets stopped.
func (m *Manager) OnProxyStopped() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.proxyActive = false

	if m.startStopMenuItem == nil {
		log.Println("startStopMenuItem is nil")
		return
	}
	m.startStopMenuItem.SetTitle("Start proxy")
	m.startStopMenuItem.SetTooltip("Start proxy")
}

func (m *Manager) onReady(ctx context.Context) func() {
	return func() {
		// Template icon adapts to light/dark menu bar automatically.
		SetTemplateIcon(m.logoBytes, m.logoBytes)
		setTooltip(m.appName)

		openMenuItem := addMenuItem("Open", "Open the application window")
		go func() {
			for range openMenuItem.ClickedCh {
				m.openWindow()
			}
		}()

		label := "Start proxy"
		if m.proxyActive {
			label = "Stop proxy"
		}
		m.startStopMenuItem = addMenuItem(label, label)
		go func() {
			for range m.startStopMenuItem.ClickedCh {
				m.mu.Lock()
				active := m.proxyActive
				m.mu.Unlock()
				if active {
					m.proxyStop()
				} else {
					m.proxyStart()
				}
			}
		}()

		addSeparator()

		quitMenuItem := addMenuItem("Quit", "Quit the application")
		go func() {
			for range quitMenuItem.ClickedCh {
				runtime.Quit(ctx)
			}
		}()
	}
}
