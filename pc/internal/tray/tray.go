package tray

import (
	"fmt"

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
	if c.FloatingBubble {
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", c.Port), 170, 190)
	}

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
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", port), 170, 190)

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
