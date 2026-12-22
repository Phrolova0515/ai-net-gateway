package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	webview "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var user32 = windows.NewLazySystemDLL("user32.dll")
var shell32 = windows.NewLazySystemDLL("shell32.dll")

func wide(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

func showError(err error) {
	windows.MessageBox(0, wide(err.Error()), wide("AI Net"), windows.MB_ICONERROR)
}
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
func attachConsole() {
	windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole").Call(0xffffffff)
	for _, stream := range []struct {
		f  **os.File
		id uint32
	}{{&os.Stdout, windows.STD_OUTPUT_HANDLE}, {&os.Stderr, windows.STD_ERROR_HANDLE}, {&os.Stdin, windows.STD_INPUT_HANDLE}} {
		if _, err := (*stream.f).Stat(); err != nil {
			if h, err := windows.GetStdHandle(stream.id); err == nil && h != 0 {
				*stream.f = os.NewFile(uintptr(h), "console")
			}
		}
	}
}
func openLogin(url string) error {
	return windows.ShellExecute(0, wide("open"), wide(url), nil, nil, windows.SW_SHOWNORMAL)
}

// NOTIFYICONDATAW uses the native pointer alignment of the running architecture.
type trayData struct {
	Size                uint32
	Hwnd                uintptr
	ID, Flags, Callback uint32
	Icon                uintptr
	Tip                 [128]uint16
	State, Mask         uint32
	Info                [256]uint16
	Version             uint32
	Title               [64]uint16
	InfoFlags           uint32
	Guid                windows.GUID
	BalloonIcon         uintptr
}

func desktop(dir, address string, wake, quit <-chan struct{}) error {
	if v, err := webviewloader.GetInstalledVersion(); err != nil || v == "" {
		return errors.New("未找到 Microsoft Edge WebView2 运行时，请修复或安装 WebView2 后重试。")
	}
	screen := user32.NewProc("GetSystemMetrics")
	width, _, _ := screen.Call(0)
	height, _, _ := screen.Call(1)
	winWidth, winHeight := uint(1280), uint(850)
	if width > 0 {
		winWidth = min(1280, max(uint(width)*93/100, 640))
	}
	if height > 0 {
		winHeight = min(850, max(uint(height)*90/100, 480))
	}
	w := webview.NewWithOptions(webview.WebViewOptions{
		DataPath: filepath.Join(dir, "webview"), AutoFocus: true,
		WindowOptions: webview.WindowOptions{Title: "AI Net", Width: winWidth, Height: winHeight, Center: true},
	})
	if w == nil {
		return errors.New("无法打开 AI Net 窗口，请检查 WebView2 运行时。")
	}
	defer w.Destroy()
	hwnd := uintptr(w.Window())
	show := user32.NewProc("ShowWindow")
	fg := user32.NewProc("SetForegroundWindow")
	raise := func() { show.Call(hwnd, 9); fg.Call(hwnd) }
	const notify = 0x8000 + 97
	hInst, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	loadImg := user32.NewProc("LoadImageW")
	destroyIcon := user32.NewProc("DestroyIcon")
	smW, _, _ := screen.Call(49)
	smH, _, _ := screen.Call(50)
	bigW, _, _ := screen.Call(11)
	bigH, _, _ := screen.Call(12)
	smallIcon, _, _ := loadImg.Call(hInst, 1, 1, smW, smH, 0)
	bigIcon, _, _ := loadImg.Call(hInst, 1, 1, bigW, bigH, 0)
	if smallIcon != 0 {
		defer destroyIcon.Call(smallIcon)
		user32.NewProc("SendMessageW").Call(hwnd, 0x0080, 0, smallIcon)
	}
	if bigIcon != 0 {
		defer destroyIcon.Call(bigIcon)
		user32.NewProc("SendMessageW").Call(hwnd, 0x0080, 1, bigIcon)
	}
	icon := smallIcon
	if icon == 0 {
		icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32512)
	}
	tray := trayData{Hwnd: hwnd, ID: 1, Flags: 7, Callback: notify, Icon: icon}
	tray.Size = uint32(unsafe.Sizeof(tray))
	copy(tray.Tip[:], windows.StringToUTF16("AI Net · 点击打开，右键显示菜单"))
	trayFn := shell32.NewProc("Shell_NotifyIconW")
	add := func() bool { ok, _, _ := trayFn.Call(0, uintptr(unsafe.Pointer(&tray))); return ok != 0 }
	restart, _, _ := user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(wide("TaskbarCreated"))))
	com := windows.NewLazySystemDLL("comctl32.dll")
	fallback := com.NewProc("DefSubclassProc")
	hasTray := false
	callback := windows.NewCallback(func(h, msg, wp, lp, id, data uintptr) uintptr {
		switch msg {
		case restart:
			if restart != 0 {
				hasTray = add()
			}
		case 0x10: // WM_CLOSE
			if hasTray {
				show.Call(hwnd, 0)
				return 0
			}
		case notify:
			switch lp {
			case 0x202:
				raise()
			case 0x205:
				menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
				defer user32.NewProc("DestroyMenu").Call(menu)
				appendItem := user32.NewProc("AppendMenuW")
				appendItem.Call(menu, 0, 1, uintptr(unsafe.Pointer(wide("打开 AI Net"))))
				appendItem.Call(menu, 0, 2, uintptr(unsafe.Pointer(wide("退出"))))
				var point struct{ X, Y int32 }
				user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point)))
				fg.Call(hwnd)
				selected, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(point.X), uintptr(point.Y), 0, hwnd, 0)
				user32.NewProc("PostMessageW").Call(hwnd, 0, 0, 0)
				if selected == 1 {
					raise()
				} else if selected == 2 {
					w.Terminate()
				}
			}
			return 0
		}
		result, _, _ := fallback.Call(h, msg, wp, lp)
		return result
	})
	if ok, _, _ := com.NewProc("SetWindowSubclass").Call(hwnd, callback, 1, 0); ok != 0 {
		hasTray = add()
		defer com.NewProc("RemoveWindowSubclass").Call(hwnd, callback, 1)
		defer trayFn.Call(2, uintptr(unsafe.Pointer(&tray)))
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-wake:
				w.Dispatch(raise)
			case <-quit:
				w.Dispatch(w.Terminate)
				return
			case <-done:
				return
			}
		}
	}()
	w.Navigate(address)
	w.Run()
	return nil
}
