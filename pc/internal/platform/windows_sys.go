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

// ShowNotification displays a native Windows Toast notification without spawning a console window.
func ShowNotification(title, message string) {
	safeTitle := strings.ReplaceAll(title, "'", "")
	safeMsg := strings.ReplaceAll(message, "'", "")
	ps := fmt.Sprintf(`
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
$template = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$nodes = $template.GetElementsByTagName("text")
$nodes.Item(0).AppendChild($template.CreateTextNode('%s')) > $null
$nodes.Item(1).AppendChild($template.CreateTextNode('%s')) > $null
$toast = [Windows.UI.Notifications.ToastNotification]::new($template)
$notifier = [Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('QuickDrop LAN')
$notifier.Show($toast)
`, safeTitle, safeMsg)

	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	_ = cmd.Start()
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
