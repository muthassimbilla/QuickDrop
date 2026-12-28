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

func setEdgeMenuLabel(item *systray.MenuItem, open bool) {
	if open {
		item.SetTitle("Hide Screen-Edge Drop Portal")
		item.SetTooltip("Hide the borderless screen-edge drop bar")
	} else {
		item.SetTitle("Show Screen-Edge Drop Portal")
		item.SetTooltip("Dock borderless drag-and-drop bar at screen edge")
	}
}

func (a *App) onReady() {
	systray.SetIcon(IconBytes)
	systray.SetTitle("QuickDrop")
	systray.SetTooltip("QuickDrop LAN — Ultra-Fast Local Transfer")

	mHub := systray.AddMenuItem("Open QuickDrop Hub", "Open QuickDrop Send, Transfers & Clipboard Hub")
	mQR := systray.AddMenuItem("Show QR Code", "Scan from your phone to pair instantly")
	mEdge := systray.AddMenuItem("Show Screen-Edge Drop Portal", "Dock borderless drag-and-drop bar at screen edge")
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
	edgeVisible := false
	if c.EdgePortal {
		edgeVisible = true
		setEdgeMenuLabel(mEdge, true)
		go func(port int, side string) {
			time.Sleep(900 * time.Millisecond)
			if !platform.IsEdgePortalOpen() {
				platform.OpenEdgePortal(port, side)
			}
		}(c.Port, c.EdgePortalSide)
	}

	// Keep tray labels smartly synced with live windows
	go func() {
		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		lastBubble := bubbleVisible
		lastEdge := edgeVisible
		for range ticker.C {
			curB := platform.IsBubbleOpen()
			if curB != lastBubble {
				lastBubble = curB
				setBubbleMenuLabel(mBubble, curB)
			}
			curE := platform.IsEdgePortalOpen()
			if curE != lastEdge {
				lastEdge = curE
				setEdgeMenuLabel(mEdge, curE)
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

			case <-mEdge.ClickedCh:
				curCfg := a.cfg.Get()
				nowOpen := platform.ToggleEdgePortal(curCfg.Port, curCfg.EdgePortalSide)
				_ = a.cfg.Update(func(cfg *config.Settings) {
					cfg.EdgePortal = nowOpen
				})
				setEdgeMenuLabel(mEdge, nowOpen)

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
