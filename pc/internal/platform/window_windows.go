//go:build windows

package platform

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	dwmapi                  = windows.NewLazySystemDLL("dwmapi.dll")
	shell32                 = windows.NewLazySystemDLL("shell32.dll")
	procDwmSetWindowAttr    = dwmapi.NewProc("DwmSetWindowAttribute")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procExtractIconW        = shell32.NewProc("ExtractIconW")
)

const (
	swRestore          = 9
	swpNoSize          = 0x0001
	swpNoMove          = 0x0002
	swpShowWindow      = 0x0040
	wmSetIcon          = 0x0080
	iconSmall          = 0
	iconBig            = 1
	dwmwaDarkMode      = 20
	dwmwaDarkModeOlder = 19
)

const nativeLockdownJS = `
(function() {
  document.addEventListener('contextmenu', function(e) {
    var t = e.target;
    if (t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.isContentEditable)) return;
    e.preventDefault();
  }, true);
  document.addEventListener('keydown', function(e) {
    var k = (e.key || '').toLowerCase();
    if (
      k === 'f12' || k === 'f5' ||
      ((e.ctrlKey || e.metaKey) && (k === 'r' || k === 'u' || k === 'p' || k === 's' || k === 'f')) ||
      ((e.ctrlKey || e.metaKey) && e.shiftKey && (k === 'i' || k === 'j' || k === 'c' || k === 'r')) ||
      (e.altKey && (k === 'arrowleft' || k === 'arrowright'))
    ) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);
  document.addEventListener('dragstart', function(e) {
    var t = e.target;
    if (t && (t.tagName === 'IMG' || t.tagName === 'A')) e.preventDefault();
  }, true);
})();
`

func windowMetaForURL(url string) (title string, fixed bool, topmost bool) {
	switch {
	case strings.Contains(url, "/local/qr"):
		return "Pair Device — QuickDrop LAN", true, true
	case strings.Contains(url, "/local/approval"):
		return "Incoming Transfer — QuickDrop LAN", true, true
	case strings.Contains(url, "/local/bubble"):
		return "QuickDrop Drop Bubble", true, true
	default:
		return "QuickDrop LAN", false, false
	}
}

func focusExistingWindowByTitle(title string) bool {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePtr)))
	if hwnd == 0 {
		return false
	}
	procShowWindow.Call(hwnd, swRestore)
	procSetForegroundWindow.Call(hwnd)
	return true
}

func OpenCompactPopup(url string, width, height int) error {
	title, fixed, topmost := windowMetaForURL(url)
	// Reuse existing native window if already open (except when switching specific Hub hash tabs)
	if !strings.Contains(url, "#") && focusExistingWindowByTitle(title) {
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return openEdgeFallback(url, width, height)
	}
	fixedFlag := "0"
	if fixed {
		fixedFlag = "1"
	}
	topFlag := "0"
	if topmost {
		topFlag = "1"
	}
	cmd := exec.Command(exePath,
		"--ui-window",
		"--url", url,
		"--title", title,
		"--w", fmt.Sprintf("%d", width),
		"--h", fmt.Sprintf("%d", height),
		"--fixed", fixedFlag,
		"--topmost", topFlag,
	)
	return cmd.Start()
}

func RunNativeWindowFromArgs(args []string) {
	fs := flag.NewFlagSet("ui-window", flag.ContinueOnError)
	urlStr := fs.String("url", "", "URL to display")
	title := fs.String("title", "QuickDrop LAN", "Window title")
	width := fs.Int("w", 920, "Window width")
	height := fs.Int("h", 600, "Window height")
	fixed := fs.Int("fixed", 0, "Fixed window size")
	topmost := fs.Int("topmost", 0, "Always on top")
	_ = fs.Parse(args)

	if *urlStr == "" {
		return
	}

	dark := IsWindowsDarkMode()
	if dark {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FF0B0F1A")
	} else {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FFF5F7FB")
	}

	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		localAppData = os.TempDir()
	}
	dataDir := filepath.Join(localAppData, "QuickDropLAN", "WebView2")
	_ = os.MkdirAll(dataDir, 0o755)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataDir,
		WindowOptions: webview2.WindowOptions{
			Title:  *title,
			Width:  uint(*width),
			Height: uint(*height),
			IconId: 1,
			Center: true,
		},
	})
	if w == nil {
		_ = openEdgeFallback(*urlStr, *width, *height)
		return
	}
	defer w.Destroy()

	hwnd := uintptr(w.Window())
	if hwnd != 0 {
		applyNativeWindowChrome(hwnd, dark, *topmost == 1)
	}

	hint := webview2.HintNone
	if *fixed == 1 {
		hint = webview2.HintFixed
	}
	w.SetSize(*width, *height, hint)
	w.Init(nativeLockdownJS)
	w.Navigate(*urlStr)
	w.Run()
}

func applyNativeWindowChrome(hwnd uintptr, dark bool, topmost bool) {
	// 1. Native Windows 11 Dark/Light title bar
	var darkVal int32
	if dark {
		darkVal = 1
	}
	procDwmSetWindowAttr.Call(hwnd, dwmwaDarkMode, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))
	procDwmSetWindowAttr.Call(hwnd, dwmwaDarkModeOlder, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))

	// 2. Apply embedded QuickDrop .exe icon directly to window title bar & taskbar
	if exePath, err := os.Executable(); err == nil {
		if exePtr, err := windows.UTF16PtrFromString(exePath); err == nil {
			hIcon, _, _ := procExtractIconW.Call(0, uintptr(unsafe.Pointer(exePtr)), 0)
			if hIcon > 1 {
				procSendMessageW.Call(hwnd, wmSetIcon, iconBig, hIcon)
				procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, hIcon)
			}
		}
	}

	// 3. Always-on-top for compact popups (QR, Incoming Approval, Floating Drop Bubble)
	if topmost {
		hwndTopmost := ^uintptr(0) // HWND_TOPMOST = -1
		procSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	}
}

func openEdgeFallback(url string, width, height int) error {
	edgePaths := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	for _, edge := range edgePaths {
		if _, err := os.Stat(edge); err == nil {
			cmd := exec.Command(edge,
				"--app="+url,
				fmt.Sprintf("--window-size=%d,%d", width, height),
			)
			return cmd.Start()
		}
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}
