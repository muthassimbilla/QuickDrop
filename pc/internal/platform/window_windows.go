//go:build windows

package platform

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	dwmapi                  = windows.NewLazySystemDLL("dwmapi.dll")
	shell32                 = windows.NewLazySystemDLL("shell32.dll")
	gdi32                   = windows.NewLazySystemDLL("gdi32.dll")
	procDwmSetWindowAttr    = dwmapi.NewProc("DwmSetWindowAttribute")
	procGetWindowLongPtrW   = user32.NewProc("GetWindowLongPtrW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procGetDpiForWindow     = user32.NewProc("GetDpiForWindow")
	procSetWindowRgn        = user32.NewProc("SetWindowRgn")
	procCreateRoundRectRgn  = gdi32.NewProc("CreateRoundRectRgn")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procSetWindowLongPtrW   = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW     = user32.NewProc("CallWindowProcW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procIsWindowVisible     = user32.NewProc("IsWindowVisible")
	procReleaseCapture      = user32.NewProc("ReleaseCapture")
	procExtractIconW        = shell32.NewProc("ExtractIconW")
)

const (
	swHide             = 0
	swShow             = 5
	swRestore          = 9
	swpNoSize          = 0x0001
	swpNoMove          = 0x0002
	swpShowWindow      = 0x0040
	wmClose            = 0x0010
	wmNCLButtonDown    = 0x00A1
	htCaption          = 2
	wmSetIcon          = 0x0080
	wmAppForceClose    = 0x8000 + 99
	iconSmall          = 0
	iconBig            = 1
	dwmwaDarkMode      = 20
	dwmwaDarkModeOlder = 19
	gwlpWndProc        = -4
	gwlStyle           = -16
	gwlExStyle         = -20
	wsPopup            = 0x80000000
	wsVisible          = 0x10000000
	wsExTopmost        = 0x00000008
	wsExToolWindow     = 0x00000080
	wsExAppWindow      = 0x00040000
	dwmwaCornerPref    = 33
	dwmwcpDoNotRound   = 1
	dwmwcpRound        = 2
	swpNoActivate      = 0x0010
	swpFrameChanged    = 0x0020
	smCxScreen         = 0
	smCyScreen         = 1
)

var origWndProc uintptr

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

func windowMetaForURL(url string) (title string, fixed bool, topmost bool, keepalive bool) {
	switch {
	case strings.Contains(url, "/local/qr"):
		return "Pair Device — QuickDrop LAN", true, true, false
	case strings.Contains(url, "/local/approval"):
		return "Incoming Transfer — QuickDrop LAN", true, true, false
	case strings.Contains(url, "/local/bubble"):
		return "QuickDrop Drop Bubble", true, true, false
	case strings.Contains(url, "/local/otp"):
		return "QuickDrop OTP", true, true, false
	default:
		return "QuickDrop LAN", false, false, true
	}
}

func findWindowByTitle(title string) uintptr {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return 0
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(titlePtr)))
	return hwnd
}

func focusExistingWindowByTitle(title string) bool {
	hwnd := findWindowByTitle(title)
	if hwnd == 0 {
		return false
	}
	procShowWindow.Call(hwnd, swShow)
	procShowWindow.Call(hwnd, swRestore)
	procSetForegroundWindow.Call(hwnd)
	return true
}

// ShowStartupSplash displays a sleek borderless QuickDrop LAN splash popup (no titlebar/buttons)
// that closes automatically into the system tray.
func ShowStartupSplash(port int) {
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/local/splash", port)
	cmd := exec.Command(exePath,
		"--ui-window",
		"--url", url,
		"--title", "QuickDrop LAN Splash",
		"--w", "336",
		"--h", "156",
		"--fixed", "1",
		"--topmost", "1",
		"--keepalive", "0",
		"--hidden", "0",
		"--splash", "1",
	)
	_ = cmd.Start()
}

// PrewarmHubWindow starts the main QuickDrop Hub window hidden in the background so opening it later is 0ms instant.
func PrewarmHubWindow(port int) {
	if findWindowByTitle("QuickDrop LAN") != 0 {
		return
	}
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/local/send#send", port)
	cmd := exec.Command(exePath,
		"--ui-window",
		"--url", url,
		"--title", "QuickDrop LAN",
		"--w", "1020",
		"--h", "640",
		"--fixed", "0",
		"--topmost", "0",
		"--keepalive", "1",
		"--hidden", "1",
	)
	_ = cmd.Start()
}


// IsBubbleOpen returns true when the Floating Drop Bubble window exists and is visible.
func IsBubbleOpen() bool {
	hwnd := findWindowByTitle("QuickDrop Drop Bubble")
	if hwnd == 0 {
		return false
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	return vis != 0
}

// ToggleBubble opens the Floating Drop Bubble if hidden, or closes it if already open.
// Returns the new visibility state (true = open, false = hidden).
func ToggleBubble(port int) bool {
	hwnd := findWindowByTitle("QuickDrop Drop Bubble")
	if hwnd != 0 {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		procPostMessageW.Call(hwnd, wmAppForceClose, 0, 0)
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
		if vis != 0 {
			return false
		}
	}
	_ = OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", port), 160, 16)
	return true
}

// CloseWarmHubWindow cleanly terminates the hidden warm Hub window when exiting QuickDrop from the tray.
func CloseWarmHubWindow() {
	for _, title := range []string{
		"QuickDrop LAN",
		"Pair Device — QuickDrop LAN",
		"Incoming Transfer — QuickDrop LAN",
		"QuickDrop Drop Bubble",
		"QuickDrop OTP",
	} {
		if hwnd := findWindowByTitle(title); hwnd != 0 {
			procPostMessageW.Call(hwnd, wmAppForceClose, 0, 0)
		}
	}
}

func OpenCompactPopup(url string, width, height int) error {
	title, fixed, topmost, keepalive := windowMetaForURL(url)
	// Instant 0ms show if already warm/open (works for Hub, QR, Approval, Bubble!)
	if focusExistingWindowByTitle(title) {
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return openEdgeFallback(url, width, height)
	}
	b2s := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	cmd := exec.Command(exePath,
		"--ui-window",
		"--url", url,
		"--title", title,
		"--w", fmt.Sprintf("%d", width),
		"--h", fmt.Sprintf("%d", height),
		"--fixed", b2s(fixed),
		"--topmost", b2s(topmost),
		"--keepalive", b2s(keepalive),
		"--hidden", "0",
		"--pill", b2s(strings.Contains(url, "/local/bubble")),
	)
	return cmd.Start()
}

func keepaliveWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmClose {
		procShowWindow.Call(hwnd, swHide)
		return 0
	}
	if msg == wmAppForceClose {
		procDestroyWindow.Call(hwnd)
		return 0
	}
	ret, _, _ := procCallWindowProcW.Call(origWndProc, hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func RunNativeWindowFromArgs(args []string) {
	fs := flag.NewFlagSet("ui-window", flag.ContinueOnError)
	urlStr := fs.String("url", "", "URL to display")
	title := fs.String("title", "QuickDrop LAN", "Window title")
	width := fs.Int("w", 1020, "Window width")
	height := fs.Int("h", 640, "Window height")
	fixed := fs.Int("fixed", 0, "Fixed window size")
	topmost := fs.Int("topmost", 0, "Always on top")
	keepalive := fs.Int("keepalive", 0, "Hide instead of close on X")
	hidden := fs.Int("hidden", 0, "Start hidden for 0ms pre-warm")
	pill := fs.Int("pill", 0, "Frameless top-center Dynamic Island pill")
	splash := fs.Int("splash", 0, "Frameless centered startup splash card")
	_ = fs.Parse(args)

	if *urlStr == "" {
		return
	}

	// Strip unused Chromium/Edge background subsystems for minimal RAM & instant startup
	_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--disable-background-networking --disable-default-apps --disable-extensions --disable-sync --disable-component-update --no-first-run")

	dark := IsWindowsDarkMode()
	if *pill == 1 {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FF0A0A0C")
	} else if dark {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FF1C1C1E")
	} else {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FFF5F5F7")
	}

	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		localAppData = os.TempDir()
	}
	dataDir := filepath.Join(localAppData, "QuickDropLAN", "WebView2")
	_ = os.MkdirAll(dataDir, 0o755)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: *hidden == 0,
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
		if *hidden == 0 {
			_ = openEdgeFallback(*urlStr, *width, *height)
		}
		return
	}
	defer w.Destroy()

	hwnd := uintptr(w.Window())
	if hwnd != 0 {
		if *pill == 1 {
			applyTopNotchPillStyle(hwnd)
			positionDynamicPill(hwnd, 160, 16, 10)
		} else if *splash == 1 {
			applyTopNotchPillStyle(hwnd)
			positionCenteredSplash(hwnd, *width, *height, 20)
		} else {
			applyNativeWindowChrome(hwnd, dark, *topmost == 1)
		}
		if *keepalive == 1 {
			cb := syscall.NewCallback(keepaliveWndProc)
			idx := gwlpWndProc
			origWndProc, _, _ = procSetWindowLongPtrW.Call(hwnd, uintptr(idx), cb)
		}
		if *hidden == 1 {
			procShowWindow.Call(hwnd, swHide)
		}
	}

	if *pill != 1 && *splash != 1 {
		hint := webview2.HintNone
		if *fixed == 1 {
			hint = webview2.HintFixed
		}
		w.SetSize(*width, *height, hint)
	}
	_ = w.Bind("qdStartDrag", func() {
		if hwnd != 0 {
			procReleaseCapture.Call()
			procPostMessageW.Call(hwnd, wmNCLButtonDown, htCaption, 0)
		}
	})
	_ = w.Bind("qdPillState", func(expanded bool) {
		if hwnd == 0 || *pill != 1 {
			return
		}
		w.Dispatch(func() {
			if expanded {
				positionDynamicPill(hwnd, 348, 60, 20)
			} else {
				positionDynamicPill(hwnd, 160, 16, 10)
			}
		})
	})
	_ = w.Bind("qdCloseSplash", func() {
		w.Dispatch(func() {
			w.Terminate()
		})
	})
	w.Init(nativeLockdownJS)
	w.Navigate(*urlStr)
	w.Run()
}

func applyTopNotchPillStyle(hwnd uintptr) {
	styleIdx := gwlStyle
	exStyleIdx := gwlExStyle
	procSetWindowLongPtrW.Call(hwnd, uintptr(styleIdx), uintptr(wsPopup|wsVisible))
	exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, uintptr(exStyleIdx))
	exStyle = (exStyle | wsExTopmost | wsExToolWindow) &^ wsExAppWindow
	procSetWindowLongPtrW.Call(hwnd, uintptr(exStyleIdx), exStyle)
	cornerPref := int32(dwmwcpDoNotRound)
	procDwmSetWindowAttr.Call(hwnd, dwmwaCornerPref, uintptr(unsafe.Pointer(&cornerPref)), unsafe.Sizeof(cornerPref))
	hwndTopmost := ^uintptr(0)
	procSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpFrameChanged|swpShowWindow)
}

func positionDynamicPill(hwnd uintptr, logicalW, logicalH, logicalRadius int) {
	dpi := uintptr(96)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 96 && d <= 384 {
			dpi = d
		}
	}
	scale := func(v int) int {
		return int((int64(v)*int64(dpi) + 48) / 96)
	}
	w := scale(logicalW)
	h := scale(logicalH)
	r := scale(logicalRadius)
	screenW, _, _ := procGetSystemMetrics.Call(smCxScreen)
	x := (int(screenW) - w) / 2
	if x < 0 {
		x = 0
	}
	hwndTopmost := ^uintptr(0)
	procSetWindowPos.Call(hwnd, hwndTopmost, uintptr(x), 0, uintptr(w), uintptr(h), swpNoActivate|swpShowWindow)
	// Flat top edge flush against screen top (y = 0) with rounded bottom corners
	rgn, _, _ := procCreateRoundRectRgn.Call(0, uintptr(int32(-r)), uintptr(w+1), uintptr(h+1), uintptr(r*2), uintptr(r*2))
	if rgn != 0 {
		procSetWindowRgn.Call(hwnd, rgn, 1)
	}
}

func positionCenteredSplash(hwnd uintptr, logicalW, logicalH, logicalRadius int) {
	dpi := uintptr(96)
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 96 && d <= 384 {
			dpi = d
		}
	}
	scale := func(v int) int {
		return int((int64(v)*int64(dpi) + 48) / 96)
	}
	w := scale(logicalW)
	h := scale(logicalH)
	r := scale(logicalRadius)
	screenW, _, _ := procGetSystemMetrics.Call(smCxScreen)
	screenH, _, _ := procGetSystemMetrics.Call(smCyScreen)
	x := (int(screenW) - w) / 2
	y := (int(screenH) - h) / 2
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	cornerPref := int32(dwmwcpRound)
	procDwmSetWindowAttr.Call(hwnd, dwmwaCornerPref, uintptr(unsafe.Pointer(&cornerPref)), unsafe.Sizeof(cornerPref))
	hwndTopmost := ^uintptr(0)
	procSetWindowPos.Call(hwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoActivate|swpShowWindow)
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(w+1), uintptr(h+1), uintptr(r*2), uintptr(r*2))
	if rgn != 0 {
		procSetWindowRgn.Call(hwnd, rgn, 1)
	}
}

func applyNativeWindowChrome(hwnd uintptr, dark bool, topmost bool) {
	var darkVal int32
	if dark {
		darkVal = 1
	}
	procDwmSetWindowAttr.Call(hwnd, dwmwaDarkMode, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))
	procDwmSetWindowAttr.Call(hwnd, dwmwaDarkModeOlder, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))

	if exePath, err := os.Executable(); err == nil {
		if exePtr, err := windows.UTF16PtrFromString(exePath); err == nil {
			hIcon, _, _ := procExtractIconW.Call(0, uintptr(unsafe.Pointer(exePtr)), 0)
			if hIcon > 1 {
				procSendMessageW.Call(hwnd, wmSetIcon, iconBig, hIcon)
				procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, hIcon)
			}
		}
	}

	if topmost {
		hwndTopmost := ^uintptr(0)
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
