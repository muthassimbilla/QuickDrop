package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"quickdrop-pc/internal/config"
	"quickdrop-pc/internal/network"
	"quickdrop-pc/internal/platform"
	"quickdrop-pc/internal/storage"
	"quickdrop-pc/internal/tray"
)

// AppVersion is injected during GitHub Actions build via -ldflags.
var AppVersion = "v1.6.6"
var AppRepo = ""

func main() {
	// Native Win32 + WebView2 UI window fast-path (zero browser, zero startup overhead)
	if len(os.Args) >= 2 && os.Args[1] == "--ui-window" {
		platform.RunNativeWindowFromArgs(os.Args[2:])
		return
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	c := cfg.Get()

	// Handle Windows Explorer Right-Click: QuickDrop.exe --send "<file_or_folder_path>" ...
	var coldStartPaths []string
	if len(os.Args) >= 3 && os.Args[1] == "--send" {
		paths := os.Args[2:]
		payload, _ := json.Marshal(map[string]any{"paths": paths})
		client := &http.Client{Timeout: 3 * time.Second}
		endpoint := fmt.Sprintf("http://127.0.0.1:%d/local/api/quick-send", c.Port)
		if resp, err := client.Post(endpoint, "application/json", bytes.NewReader(payload)); err == nil {
			_ = resp.Body.Close()
			return
		}
		coldStartPaths = paths
	}

	// Prevent running duplicate instances of QuickDrop PC
	if !platform.AcquireSingleInstance() {
		if len(coldStartPaths) > 0 {
			// Another right-click process is starting QuickDrop; retry posting our files until server is ready
			payload, _ := json.Marshal(map[string]any{"paths": coldStartPaths})
			client := &http.Client{Timeout: 2 * time.Second}
			endpoint := fmt.Sprintf("http://127.0.0.1:%d/local/api/quick-send", c.Port)
			for i := 0; i < 16; i++ {
				time.Sleep(250 * time.Millisecond)
				if resp, err := client.Post(endpoint, "application/json", bytes.NewReader(payload)); err == nil {
					_ = resp.Body.Close()
					return
				}
			}
			return
		}
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", c.Port), 1020, 640)
		return
	}

	// Apply default-ON Windows Startup & Explorer Right-Click integration automatically
	if c.StartWithWindows {
		_ = platform.SetStartup(true)
	}
	if c.ContextMenu {
		_ = platform.SetContextMenu(true)
	}

	if err := storage.EnsureFolderStructure(c.SaveDir); err != nil {
		log.Printf("Warning: could not initialize folders: %v", err)
	}

	resumer, err := storage.NewResumeManager(cfg.ConfigDir())
	if err != nil {
		log.Fatalf("Failed to initialize resume manager: %v", err)
	}

	disc := network.NewDiscoveryService(c.DeviceID, c.DeviceName, c.Port, c.DiscoveryPort)
	disc.Start()

	network.SetBuildMeta(AppVersion, AppRepo)
	srv := network.NewServer(cfg, resumer, disc)
	if err := srv.Start(); err != nil {
		log.Fatalf("Failed to start transfer server: %v", err)
	}

	srv.StartClipboardWatcher()
	if len(coldStartPaths) > 0 {
		go func(ps []string) {
			time.Sleep(900 * time.Millisecond)
			srv.EnqueueQuickSend(ps)
		}(coldStartPaths)
	}

	// Show sleek borderless startup splash card, notify tray, then silently pre-warm Hub & Receive Preview (0ms first open, zero flash)
	go func() {
		time.Sleep(220 * time.Millisecond)
		platform.ShowStartupSplash(c.Port)
		time.Sleep(2350 * time.Millisecond)
		platform.ShowNotification("QuickDrop LAN is Running", "Minimized to the system tray. Click the QuickDrop icon anytime to open.")
		time.Sleep(350 * time.Millisecond)
		cur := cfg.Get()
		platform.PrewarmHubWindow(cur.Port)
		if cur.ReceivePopupCard {
			time.Sleep(450 * time.Millisecond)
			platform.PrewarmReceivePreview(cur.Port, cur.EdgePortalSide)
		}
	}()

	appTray := tray.New(cfg, srv, func() {
		platform.CloseWarmHubWindow()
		platform.SetKeepAwake(false)
		disc.Stop()
		srv.StopWebShare()
		srv.Stop()
	})

	appTray.Run()
}
