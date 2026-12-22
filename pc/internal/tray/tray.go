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
	systray.SetTooltip("QuickDrop LAN — Ready for ultra-fast transfers")

	mSend := systray.AddMenuItem("Send File / Folder...", "Send files, folders, or text to a paired phone or PC")
	mSendClip := systray.AddMenuItem("Send PC Clipboard", "Send current Windows clipboard text to paired devices")
	mQR := systray.AddMenuItem("Show QR Code", "Scan from your phone to pair instantly")
	mOpenFolder := systray.AddMenuItem("Open Received Folder", "Open the QuickDrop downloads directory")
	systray.AddSeparator()

	c := a.cfg.Get()
	mAutoAccept := systray.AddMenuItemCheckbox("Auto-Accept (Trusted Devices)", "Automatically accept transfers from trusted devices", c.GlobalAutoAccept)
	mAutoCopy := systray.AddMenuItemCheckbox("Auto-Copy Received Text", "Automatically copy incoming text to clipboard", c.AutoCopyText)
	mStartup := systray.AddMenuItemCheckbox("Start with Windows", "Launch QuickDrop silently in system tray at startup", c.StartWithWindows)
	mContext := systray.AddMenuItemCheckbox("Right-Click 'Send via QuickDrop'", "Add Send via QuickDrop to Windows Explorer right-click menu", c.ContextMenu)
	systray.AddSeparator()

	mSettings := systray.AddMenuItem("Settings, Devices & Transfers...", "Manage saved devices, approvals, firewall, and settings")
	mQuit := systray.AddMenuItem("Exit QuickDrop", "Stop QuickDrop background service")

	go func() {
		for {
			select {
			case <-mSend.ClickedCh:
				port := a.cfg.Get().Port
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send", port), 920, 560)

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
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/qr", port), 410, 490)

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
				_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/settings", port), 560, 680)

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
