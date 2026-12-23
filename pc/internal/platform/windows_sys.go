//go:build windows

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
	cfUnicodeText    = 13
	gmemMoveable     = 0x0002
	createNoWindow   = 0x08000000
)

var (
	kernel32               = windows.NewLazySystemDLL("kernel32.dll")
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procSetThreadExecState = kernel32.NewProc("SetThreadExecutionState")
	procGlobalAlloc        = kernel32.NewProc("GlobalAlloc")
	procGlobalLock         = kernel32.NewProc("GlobalLock")
	procGlobalUnlock       = kernel32.NewProc("GlobalUnlock")
	procOpenClipboard      = user32.NewProc("OpenClipboard")
	procCloseClipboard     = user32.NewProc("CloseClipboard")
	procEmptyClipboard     = user32.NewProc("EmptyClipboard")
	procSetClipboardData   = user32.NewProc("SetClipboardData")
	procGetClipboardData   = user32.NewProc("GetClipboardData")
	procKeybdEvent         = user32.NewProc("keybd_event")
	procLockWorkStation    = user32.NewProc("LockWorkStation")
)

func SetKeepAwake(enable bool) {
	if enable {
		procSetThreadExecState.Call(uintptr(esContinuous | esSystemRequired))
	} else {
		procSetThreadExecState.Call(uintptr(esContinuous))
	}
}

func GetFreeDiskSpace(dirPath string) (uint64, error) {
	abs, err := filepath.Abs(dirPath)
	if err != nil {
		return 0, err
	}
	p, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return 0, err
	}
	return freeBytesAvailable, nil
}

func SetStartup(enable bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("failed to open Windows startup registry key: %w", err)
	}
	defer k.Close()

	const appName = "QuickDropLAN"
	if !enable {
		err = k.DeleteValue(appName)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(appName, fmt.Sprintf(`"%s"`, exePath))
}

// SetContextMenu registers or removes "Send via QuickDrop" in Windows Explorer right-click menus (HKCU, no Admin needed).
func SetContextMenu(enable bool) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	roots := []string{
		`Software\Classes\*\shell\QuickDropSend`,
		`Software\Classes\Directory\shell\QuickDropSend`,
	}

	if !enable {
		for _, r := range roots {
			_ = registry.DeleteKey(registry.CURRENT_USER, r+`\command`)
			_ = registry.DeleteKey(registry.CURRENT_USER, r)
		}
		return nil
	}

	for _, r := range roots {
		k, _, err := registry.CreateKey(registry.CURRENT_USER, r, registry.SET_VALUE)
		if err != nil {
			return err
		}
		_ = k.SetStringValue("", "Send via QuickDrop")
		_ = k.SetStringValue("Icon", exePath)
		_ = k.Close()

		ck, _, err := registry.CreateKey(registry.CURRENT_USER, r+`\command`, registry.SET_VALUE)
		if err != nil {
			return err
		}
		_ = ck.SetStringValue("", fmt.Sprintf(`"%s" --send "%%1"`, exePath))
		_ = ck.Close()
	}
	return nil
}

// ShowNotification displays a native Windows 10/11 notification (Toast with NotifyIcon fallback) without a console window.
func ShowNotification(title, message string) {
	safeTitle := strings.ReplaceAll(strings.ReplaceAll(title, "'", ""), "`", "")
	safeMsg := strings.ReplaceAll(strings.ReplaceAll(message, "'", ""), "`", "")
	ps := fmt.Sprintf(`
try {
  Add-Type -AssemblyName System.Windows.Forms
  Add-Type -AssemblyName System.Drawing
  $n = New-Object System.Windows.Forms.NotifyIcon
  $exe = [System.Diagnostics.Process]::GetCurrentProcess().MainModule.FileName
  $n.Icon = [System.Drawing.Icon]::ExtractAssociatedIcon($exe)
  $n.BalloonTipIcon = [System.Windows.Forms.ToolTipIcon]::Info
  $n.BalloonTipTitle = '%s'
  $n.BalloonTipText = '%s'
  $n.Visible = $true
  $n.ShowBalloonTip(4500)
  Start-Sleep -Milliseconds 4800
  $n.Dispose()
} catch {}
`, safeTitle, safeMsg)

	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	_ = cmd.Start()
}

// IsWindowsDarkMode returns true when Windows 10/11 Apps theme is set to Dark mode.
func IsWindowsDarkMode() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("AppsUseLightTheme")
	if err != nil {
		return false
	}
	return val == 0
}

// ReadClipboardImage extracts a PNG image from the Windows clipboard if one is present.
func ReadClipboardImage() ([]byte, error) {
	tmpFile := filepath.Join(os.TempDir(), fmt.Sprintf("qd_clip_read_%d.png", os.Getpid()))
	_ = os.Remove(tmpFile)
	ps := fmt.Sprintf(`
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
if ([System.Windows.Forms.Clipboard]::ContainsImage()) {
  $img = [System.Windows.Forms.Clipboard]::GetImage()
  if ($img -ne $null) {
    $img.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)
    $img.Dispose()
  }
}
`, strings.ReplaceAll(tmpFile, "'", "''"))
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(tmpFile)
	_ = os.Remove(tmpFile)
	if err != nil {
		return nil, nil
	}
	return data, nil
}

// WriteClipboardImage writes PNG/JPEG image bytes into the Windows clipboard.
func WriteClipboardImage(imgBytes []byte) error {
	tmpFile := filepath.Join(os.TempDir(), fmt.Sprintf("qd_clip_write_%d.png", os.Getpid()))
	if err := os.WriteFile(tmpFile, imgBytes, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmpFile)
	ps := fmt.Sprintf(`
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$img = [System.Drawing.Image]::FromFile('%s')
[System.Windows.Forms.Clipboard]::SetImage($img)
$img.Dispose()
`, strings.ReplaceAll(tmpFile, "'", "''"))
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return cmd.Run()
}

// FixWindowsFirewall prompts UAC once to allow QuickDrop TCP & UDP ports through Windows Defender Firewall.
func FixWindowsFirewall(httpPort, discoveryPort int) error {
	ps := fmt.Sprintf(
		`Start-Process netsh -Verb RunAs -WindowStyle Hidden -ArgumentList 'advfirewall firewall add rule name="QuickDrop LAN TCP" dir=in action=allow protocol=TCP localport=%d'; `+
			`Start-Process netsh -Verb RunAs -WindowStyle Hidden -ArgumentList 'advfirewall firewall add rule name="QuickDrop LAN UDP" dir=in action=allow protocol=UDP localport=%d'`,
		httpPort, discoveryPort,
	)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return cmd.Start()
}

func WriteClipboard(text string) error {
	utf16Data, err := syscall.UTF16FromString(text)
	if err != nil {
		return err
	}
	sizeBytes := uintptr(len(utf16Data) * 2)

	r, _, err := procOpenClipboard.Call(0)
	if r == 0 {
		return fmt.Errorf("OpenClipboard failed: %w", err)
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, sizeBytes)
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed: %w", err)
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return fmt.Errorf("GlobalLock failed: %w", err)
	}

	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(utf16Data))
	copy(dst, utf16Data)
	procGlobalUnlock.Call(hMem)

	res, _, err := procSetClipboardData.Call(cfUnicodeText, hMem)
	if res == 0 {
		return fmt.Errorf("SetClipboardData failed: %w", err)
	}
	return nil
}

func ReadClipboard() (string, error) {
	r, _, err := procOpenClipboard.Call(0)
	if r == 0 {
		return "", fmt.Errorf("OpenClipboard failed: %w", err)
	}
	defer procCloseClipboard.Call()

	hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hMem == 0 {
		return "", nil
	}

	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", nil
	}
	defer procGlobalUnlock.Call(hMem)

	return windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr))), nil
}

func OpenFolder(dirPath string) error {
	return exec.Command("explorer.exe", filepath.Clean(dirPath)).Start()
}

func OpenCompactPopup(url string, width, height int) error {
	profile := "hub"
	switch {
	case strings.Contains(url, "/local/qr"):
		profile = "qr"
	case strings.Contains(url, "/local/approval"):
		profile = "approval"
	case strings.Contains(url, "/local/bubble"):
		profile = "bubble"
	}
	profileDir := filepath.Join(os.TempDir(), "QuickDropLAN_Win", profile)
	_ = os.MkdirAll(profileDir, 0o755)

	edgePaths := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	for _, edge := range edgePaths {
		if _, err := os.Stat(edge); err == nil {
			cmd := exec.Command(edge,
				"--user-data-dir="+profileDir,
				"--app="+url,
				fmt.Sprintf("--window-size=%d,%d", width, height),
				"--no-first-run",
				"--no-default-browser-check",
				"--disable-extensions",
			)
			return cmd.Start()
		}
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

var singleInstanceHandle windows.Handle

// AcquireSingleInstance ensures only one instance of QuickDrop LAN runs at a time on Windows.
func AcquireSingleInstance() bool {
	namePtr, err := windows.UTF16PtrFromString("Global\\QuickDropLAN_SingleInstance_Mutex")
	if err != nil {
		return true
	}
	h, err := windows.CreateMutex(nil, false, namePtr)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return false
	}
	if err != nil {
		return true
	}
	singleInstanceHandle = h
	return true
}

func OpenFile(filePath string) error {
	clean := filepath.Clean(filePath)
	cmd := exec.Command("cmd", "/c", "start", "", clean)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return cmd.Start()
}

func LocateFile(filePath string) error {
	clean := filepath.Clean(filePath)
	return exec.Command("explorer.exe", "/select,"+clean).Start()
}

func OpenURL(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		return fmt.Errorf("only http/https URLs are allowed")
	}
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", trimmed)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return cmd.Start()
}

func CaptureScreenshotPNG() ([]byte, error) {
	tmpFile := filepath.Join(os.TempDir(), fmt.Sprintf("qd_screen_%d.png", os.Getpid()))
	_ = os.Remove(tmpFile)
	ps := fmt.Sprintf(`
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$bounds = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
$bmp = New-Object System.Drawing.Bitmap($bounds.Width, $bounds.Height)
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.CopyFromScreen($bounds.Location, [System.Drawing.Point]::Empty, $bounds.Size)
$bmp.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)
$g.Dispose()
$bmp.Dispose()
`, strings.ReplaceAll(tmpFile, "'", "''"))
	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("screenshot capture failed: %w", err)
	}
	data, err := os.ReadFile(tmpFile)
	_ = os.Remove(tmpFile)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("screenshot file was empty")
	}
	return data, nil
}

func SendMediaKey(action string) error {
	const keyEventKeyUp = 0x0002
	var vk uintptr
	switch action {
	case "vol_up":
		vk = 0xAF
	case "vol_down":
		vk = 0xAE
	case "vol_mute":
		vk = 0xAD
	case "play_pause":
		vk = 0xB3
	case "next_track":
		vk = 0xB0
	case "prev_track":
		vk = 0xB1
	case "lock_screen":
		procLockWorkStation.Call()
		return nil
	default:
		return fmt.Errorf("unsupported remote command: %s", action)
	}
	procKeybdEvent.Call(vk, 0, 0, 0)
	procKeybdEvent.Call(vk, 0, keyEventKeyUp, 0)
	return nil
}
