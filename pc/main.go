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
var AppVersion = "v1.4.12"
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

	// Handle Windows Explorer Right-Click: QuickDrop.exe --send "<file_or_folder_path>"
	if len(os.Args) >= 3 && os.Args[1] == "--send" {
		payload, _ := json.Marshal(map[string]string{"path": os.Args[2]})
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Post(
			fmt.Sprintf("http://127.0.0.1:%d/local/api/quick-send", c.Port),
			"application/json",
			bytes.NewReader(payload),
		)
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		// If tray instance is not running yet, continue starting it below and open send popup
		go func(target string) {
			time.Sleep(1200 * time.Millisecond)
			_, _ = client.Post(
				fmt.Sprintf("http://127.0.0.1:%d/local/api/quick-send", c.Port),
				"application/json",
				bytes.NewReader(payload),
			)
		}(os.Args[2])
	}

	// Prevent running duplicate instances of QuickDrop PC
	if !platform.AcquireSingleInstance() {
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", c.Port), 920, 600)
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

	// Pre-warm native Hub window silently in background for 0ms instant open
	go func() {
		time.Sleep(350 * time.Millisecond)
		platform.PrewarmHubWindow(c.Port)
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
