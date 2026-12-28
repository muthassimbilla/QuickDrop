//go:build !windows

package platform

import (
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
)

func SetKeepAwake(enable bool) {}

func GetFreeDiskSpace(dirPath string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dirPath, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func SetStartup(enable bool) error { return nil }

func SetContextMenu(enable bool) error { return nil }

func ShowNotification(title, message string) {}

func FixWindowsFirewall(httpPort, discoveryPort int) error { return nil }

func WriteClipboard(text string) error {
	return fmt.Errorf("clipboard write not implemented on %s", runtime.GOOS)
}

func ReadClipboard() (string, error) {
	return "", fmt.Errorf("clipboard read not implemented on %s", runtime.GOOS)
}

func OpenFolder(dirPath string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", dirPath).Start()
	}
	return exec.Command("xdg-open", dirPath).Start()
}

func OpenCompactPopup(url string, width, height int) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}

func IsWindowsDarkMode() bool { return false }

func ReadClipboardImage() ([]byte, error) { return nil, nil }

func WriteClipboardImage(imgBytes []byte) error {
	return fmt.Errorf("clipboard image write not implemented on %s", runtime.GOOS)
}

func AcquireSingleInstance() bool { return true }

func OpenFile(filePath string) error {
	return OpenFolder(filePath)
}

func LocateFile(filePath string) error {
	return OpenFolder(filePath)
}

func OpenURL(rawURL string) error {
	return OpenFolder(rawURL)
}

func CaptureScreenshotPNG() ([]byte, error) {
	return nil, fmt.Errorf("screenshot capture is only supported on Windows")
}

func SendMediaKey(action string) error {
	return fmt.Errorf("remote media control is only supported on Windows")
}

func RunNativeWindowFromArgs(args []string) {}

func ShowStartupSplash(port int) {}

func PrewarmHubWindow(port int) {}

func CloseWarmHubWindow() {}

func IsBubbleOpen() bool { return false }

func ToggleBubble(port int) bool { return false }

func IsEdgePortalOpen() bool { return false }

func OpenEdgePortal(port int, side string) {}

func CloseEdgePortal() {}

func ToggleEdgePortal(port int, side string) bool { return false }

func PrewarmReceivePreview(port int, side string) {}

func ShowReceivePreview(port int, side string) {}

func HideReceivePreview() {}

func HideCmdWindow(cmd *exec.Cmd) {}
