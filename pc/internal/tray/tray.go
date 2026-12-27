package tray

import (
	"fmt"
	"time"

	"fyne.io/systray"

	"quickdrop-pc/internal/config"
	"quickdrop-pc/internal/network"
	"quickdrop-pc/internal/platform"
)

type App struct {
	cfg    *config.Store
	srv    *network.Server
	onQuit func()
}

func New(cfg *config.Store, srv *network.Server, onQuit func()) *App {
	return &App{cfg: cfg, srv: srv, onQuit: onQuit}
}

func (a *App) Run() {
	systray.Run(a.onReady, a.onExit)
}

func setBubbleMenuLabel(item *systray.MenuItem, open bool) {
	if open {
		item.SetTitle("Hide Floating Drop Bubble")
		item.SetTooltip("Hide the mini desktop drop target")
	} else {
		item.SetTitle("Show Floating Drop Bubble")
		item.SetTooltip("Open mini desktop drop target")
	}
}

func (a *App) onReady() {
	systray.SetIcon(IconBytes)
	systray.SetTitle("QuickDrop")
	systray.SetTooltip("QuickDrop LAN — Ultra-Fast Local Transfer")

	mHub := systray.AddMenuItem("Open QuickDrop Hub", "Open QuickDrop Send, Transfers & Clipboard Hub")
	mQR := systray.AddMenuItem("Show QR Code", "Scan from your phone to pair instantly")
	mBubble := systray.AddMenuItem("Show Floating Drop Bubble", "Open mini desktop drop target")
	mOpenFolder := systray.AddMenuItem("Open Received Folder", "Open the QuickDrop downloads directory")
	mSettings := systray.AddMenuItem("Settings...", "Configure device name, permissions & preferences")
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("Exit QuickDrop", "Stop QuickDrop background service")

	c := a.cfg.Get()
	bubbleVisible := false
	if c.FloatingBubble {
		bubbleVisible = true
		setBubbleMenuLabel(mBubble, true)
		go func(port int) {
			time.Sleep(600 * time.Millisecond)
			if !platform.IsBubbleOpen() {
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", port), 160, 16)
			}
		}(c.Port)
	}

	// Keep tray label smartly synced even if user closes bubble with X or toggles it from Hub
	go func() {
		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		last := bubbleVisible
		for range ticker.C {
			cur := platform.IsBubbleOpen()
			if cur != last {
				last = cur
				setBubbleMenuLabel(mBubble, cur)
			}
		}
	}()

	go func() {
		for {
			select {
			case <-mHub.ClickedCh:
				port := a.cfg.Get().Port
				a.srv.SwitchHubTab("send")
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", port), 1020, 640)

			case <-mQR.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/qr", port), 320, 410)

			case <-mBubble.ClickedCh:
				port := a.cfg.Get().Port
				nowOpen := platform.ToggleBubble(port)
				_ = a.cfg.Update(func(cfg *config.Settings) {
					cfg.FloatingBubble = nowOpen
				})
				setBubbleMenuLabel(mBubble, nowOpen)

			case <-mOpenFolder.ClickedCh:
				_ = platform.OpenFolder(a.cfg.Get().SaveDir)

			case <-mSettings.ClickedCh:
				port := a.cfg.Get().Port
				a.srv.SwitchHubTab("settings")
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#settings", port), 1020, 640)

			case <-mQuit.ClickedCh:
				systray.Quit()
				return
			}
		}
	}()
}

func (a *App) onExit() {
	if a.onQuit != nil {
		a.onQuit()
	}
}
