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

	mSend := systray.AddMenuItem("Send Files / Clipboard...", "Open QuickDrop Send Hub")
	mTransfers := systray.AddMenuItem("Transfers & Media Filter...", "View Received & Sent files with Open/Locate")
	mClipboard := systray.AddMenuItem("Clipboard History Vault...", "View recent copied text and images")
	mScreenshot := systray.AddMenuItem("Send PC Screenshot to Phone", "Capture screen and send to paired phone")
	mBubble := systray.AddMenuItem("Show Floating Drop Bubble", "Open mini always-ready desktop drop target")
	mSendClip := systray.AddMenuItem("Quick Send PC Clipboard", "Send current Windows clipboard immediately")
	mQR := systray.AddMenuItem("Show QR Code", "Scan from your phone to pair instantly")
	mOpenFolder := systray.AddMenuItem("Open Received Folder", "Open the QuickDrop downloads directory")
	systray.AddSeparator()

	c := a.cfg.Get()
	mAutoAccept := systray.AddMenuItemCheckbox("Auto-Accept (Trusted Devices)", "Automatically accept transfers from trusted devices", c.GlobalAutoAccept)
	mAutoCopy := systray.AddMenuItemCheckbox("Auto-Copy Received Clipboard", "Automatically copy incoming text & images to clipboard", c.AutoCopyText)
	mAutoLinks := systray.AddMenuItemCheckbox("Auto-Open Received Links", "Open incoming http/https links in browser", c.AutoOpenLinks)
	mStartup := systray.AddMenuItemCheckbox("Start with Windows", "Launch QuickDrop silently in system tray at startup", c.StartWithWindows)
	mContext := systray.AddMenuItemCheckbox("Right-Click 'Send via QuickDrop'", "Add Send via QuickDrop to Windows Explorer right-click menu", c.ContextMenu)
	systray.AddSeparator()

	mSettings := systray.AddMenuItem("Devices, Permissions & Settings...", "Manage PC name, remote permissions, firewall, and settings")
	mQuit := systray.AddMenuItem("Exit QuickDrop", "Stop QuickDrop background service")

	if c.FloatingBubble {
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", c.Port), 160, 175)
	}

	go func() {
		for {
			select {
			case <-mSend.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", port), 900, 580)

			case <-mTransfers.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#transfers", port), 900, 580)

			case <-mClipboard.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#clipboard", port), 900, 580)

			case <-mBubble.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", port), 160, 175)

			case <-mScreenshot.ClickedCh:
				go func() {
					pngBytes, err := platform.CaptureScreenshotPNG()
					if err != nil {
						platform.ShowNotification("Screenshot Failed", err.Error())
						return
					}
					sent := 0
					for id := range a.cfg.Get().TrustedDevices {
						if err := a.srv.SendClipboardImageToDevice(id, pngBytes); err == nil {
							sent++
						}
					}
					if sent > 0 {
						platform.ShowNotification("Screenshot Sent", fmt.Sprintf("Sent PC screenshot to %d online device(s).", sent))
					} else {
						platform.ShowNotification("Screenshot Not Sent", "No paired device is currently online.")
					}
				}()

			case <-mSendClip.ClickedCh:
				imgBytes, _ := platform.ReadClipboardImage()
				if len(imgBytes) > 0 {
					sent := 0
					for id := range a.cfg.Get().TrustedDevices {
						if err := a.srv.SendClipboardImageToDevice(id, imgBytes); err == nil {
							sent++
						}
					}
					if sent > 0 {
						platform.ShowNotification("Clipboard Image Sent", fmt.Sprintf("Sent clipboard image to %d online device(s).", sent))
					} else {
						platform.ShowNotification("Clipboard Not Sent", "No paired device is currently online.")
					}
					continue
				}
				text, err := platform.ReadClipboard()
				if err != nil || text == "" {
					platform.ShowNotification("QuickDrop Clipboard", "Your PC clipboard is empty.")
					continue
				}
				sent := 0
				for id := range a.cfg.Get().TrustedDevices {
					if err := a.srv.SendTextToDevice(id, text); err == nil {
						sent++
					}
				}
				if sent > 0 {
					platform.ShowNotification("Clipboard Sent", fmt.Sprintf("Sent clipboard to %d online device(s).", sent))
				} else {
					platform.ShowNotification("Clipboard Not Sent", "No paired device is currently online.")
				}

			case <-mQR.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/qr", port), 320, 390)

			case <-mOpenFolder.ClickedCh:
				_ = platform.OpenFolder(a.cfg.Get().SaveDir)

			case <-mAutoAccept.ClickedCh:
				next := !mAutoAccept.Checked()
				if next {
					mAutoAccept.Check()
				} else {
					mAutoAccept.Uncheck()
				}
				_ = a.cfg.Update(func(s *config.Settings) { s.GlobalAutoAccept = next })

			case <-mAutoCopy.ClickedCh:
				next := !mAutoCopy.Checked()
				if next {
					mAutoCopy.Check()
				} else {
					mAutoCopy.Uncheck()
				}
				_ = a.cfg.Update(func(s *config.Settings) { s.AutoCopyText = next })

			case <-mAutoLinks.ClickedCh:
				next := !mAutoLinks.Checked()
				if next {
					mAutoLinks.Check()
				} else {
					mAutoLinks.Uncheck()
				}
				_ = a.cfg.Update(func(s *config.Settings) { s.AutoOpenLinks = next })

			case <-mStartup.ClickedCh:
				next := !mStartup.Checked()
				if err := platform.SetStartup(next); err == nil {
					if next {
						mStartup.Check()
					} else {
						mStartup.Uncheck()
					}
					_ = a.cfg.Update(func(s *config.Settings) { s.StartWithWindows = next })
				}

			case <-mContext.ClickedCh:
				next := !mContext.Checked()
				if err := platform.SetContextMenu(next); err == nil {
					if next {
						mContext.Check()
					} else {
						mContext.Uncheck()
					}
					_ = a.cfg.Update(func(s *config.Settings) { s.ContextMenu = next })
				}

			case <-mSettings.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#settings", port), 900, 580)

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
