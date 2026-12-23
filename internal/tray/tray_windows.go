//go:build windows

package tray

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/luckfu/gemini-hands/internal/auth"
)

const (
	wmDestroy           = 0x0002
	wmClose             = 0x0010
	wmCommand           = 0x0111
	wmPowerBroadcast    = 0x0218
	wmUser              = 0x0400
	wmTrayCallback      = wmUser + 1
	wmTrayUpdate        = wmUser + 2
	wmTrayNotify        = wmUser + 3
	wmLButtonDblClk     = 0x0203
	wmRButtonUp         = 0x0205
	wmContextMenu       = 0x007B
	ninBalloonUserClick = wmUser + 5

	pbtApmResumeSuspend   = 0x0007
	pbtApmResumeAutomatic = 0x0012

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifWarning = 0x00000002

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800

	tpmBottomAlign = 0x0020
	tpmLeftAlign   = 0x0000
	tpmRightButton = 0x0002

	cmdStatus     = 1001
	cmdConfig     = 1002
	cmdApproval   = 1003
	cmdCopyMCP    = 1004
	cmdCopyToken  = 1005
	cmdRestart    = 1006
	cmdStop       = 1007
	cmdViewLogs   = 1008
	cmdExportDiag = 1009
	cmdAutoStart  = 1010

	createNoWindow = 0x08000000
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW   = user32.NewProc("RegisterClassExW")
	procCreateWindowExW    = user32.NewProc("CreateWindowExW")
	procDestroyWindow      = user32.NewProc("DestroyWindow")
	procDefWindowProcW     = user32.NewProc("DefWindowProcW")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procTranslateMessage   = user32.NewProc("TranslateMessage")
	procDispatchMessageW   = user32.NewProc("DispatchMessageW")
	procPostMessageW       = user32.NewProc("PostMessageW")
	procPostQuitMessage    = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	procAppendMenuW        = user32.NewProc("AppendMenuW")
	procTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	procDestroyMenu        = user32.NewProc("DestroyMenu")
	procSetForegroundWnd   = user32.NewProc("SetForegroundWindow")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procCreateIconIndirect = user32.NewProc("CreateIconIndirect")
	procDestroyIcon        = user32.NewProc("DestroyIcon")
	procShellNotifyIconW   = shell32.NewProc("Shell_NotifyIconW")
	procCreateBitmap       = gdi32.NewProc("CreateBitmap")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type point struct {
	X int32
	Y int32
}

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  uintptr
	hbmColor uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

var (
	activeTrayMu sync.Mutex
	activeTray   *Controller
)

// Controller manages a running Windows system tray icon.
type Controller struct {
	opt Options

	mu          sync.Mutex
	hwnd        uintptr
	closed      bool
	state       State
	tooltip     string
	notifyTitle string
	notifyBody  string
	icons       [3]uintptr
	ready       chan struct{}
}

func startPlatform(ctx context.Context, opt Options) *Controller {
	c := &Controller{
		opt:     opt,
		state:   StateHealthy,
		tooltip: "Gemini Hands - 运行中",
		ready:   make(chan struct{}),
	}
	go c.run(ctx)
	return c
}

// SetState updates the tray icon color and tooltip text.
func (c *Controller) SetState(st State, tooltip string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.state = st
	if strings.TrimSpace(tooltip) != "" {
		c.tooltip = tooltip
	}
	hwnd := c.hwnd
	closed := c.closed
	c.mu.Unlock()
	if !closed && hwnd != 0 {
		procPostMessageW.Call(hwnd, wmTrayUpdate, 0, 0)
	}
}

// Notify pops a native Windows tray balloon notification.
func (c *Controller) Notify(title, body string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.notifyTitle = title
	c.notifyBody = body
	hwnd := c.hwnd
	closed := c.closed
	c.mu.Unlock()
	if !closed && hwnd != 0 {
		procPostMessageW.Call(hwnd, wmTrayNotify, 0, 0)
	}
}

// Close removes the tray icon and stops its Win32 message loop.
func (c *Controller) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	hwnd := c.hwnd
	c.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func (c *Controller) run(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString("GeminiHandsTrayWndClass")
	wndTitle, _ := windows.UTF16PtrFromString("Gemini Hands Tray")

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(trayWndProc),
		hInstance:     hInst,
		lpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(wndTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		close(c.ready)
		return
	}

	c.icons[StateHealthy] = createCircleIcon(0x2e, 0x7d, 0x32)  // Green
	c.icons[StateApproval] = createCircleIcon(0xf9, 0xa8, 0x25) // Amber
	c.icons[StateError] = createCircleIcon(0xc6, 0x28, 0x28)    // Red

	activeTrayMu.Lock()
	activeTray = c
	activeTrayMu.Unlock()

	c.mu.Lock()
	c.hwnd = hwnd
	closed := c.closed
	c.mu.Unlock()
	close(c.ready)

	if closed {
		procDestroyWindow.Call(hwnd)
		return
	}

	c.applyIcon(nimAdd, false)

	go func() {
		<-ctx.Done()
		c.Close()
	}()

	var m msgStruct
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	for _, ic := range c.icons {
		if ic != 0 {
			procDestroyIcon.Call(ic)
		}
	}
	activeTrayMu.Lock()
	if activeTray == c {
		activeTray = nil
	}
	activeTrayMu.Unlock()
}

func (c *Controller) applyIcon(action uintptr, withBalloon bool) {
	c.mu.Lock()
	st := c.state
	tip := c.tooltip
	title := c.notifyTitle
	body := c.notifyBody
	hwnd := c.hwnd
	c.mu.Unlock()
	if hwnd == 0 {
		return
	}
	if int(st) < 0 || int(st) >= len(c.icons) {
		st = StateHealthy
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	nid.uFlags = nifMessage | nifIcon | nifTip
	nid.uCallbackMessage = wmTrayCallback
	nid.hIcon = c.icons[st]
	copyUTF16(nid.szTip[:], tip)
	if withBalloon && body != "" {
		nid.uFlags |= nifInfo
		copyUTF16(nid.szInfoTitle[:], title)
		copyUTF16(nid.szInfo[:], body)
		if st == StateError || st == StateApproval {
			nid.dwInfoFlags = niifWarning
		} else {
			nid.dwInfoFlags = niifInfo
		}
	}
	procShellNotifyIconW.Call(action, uintptr(unsafe.Pointer(&nid)))
}

func (c *Controller) showMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	c.mu.Lock()
	stLabel := c.tooltip
	c.mu.Unlock()
	if v := strings.TrimSpace(c.opt.Version); v != "" {
		stLabel = "v" + strings.TrimPrefix(v, "v") + " · " + stLabel
	}
	appendMenuText(menu, mfString|mfGrayed, 0, stLabel)
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuText(menu, mfString, cmdStatus, "打开运行状态与诊断页")
	appendMenuText(menu, mfString, cmdConfig, "打开可视化配置页")
	appendMenuText(menu, mfString, cmdApproval, "打开审批页 (/web)")
	appendMenuText(menu, mfString, cmdViewLogs, "查看实时日志 (logs --follow)")
	appendMenuText(menu, mfString, cmdExportDiag, "一键导出诊断包")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuText(menu, mfString, cmdCopyMCP, "复制 MCP 地址")
	appendMenuText(menu, mfString, cmdCopyToken, "复制主人密码")
	autoFlags := uintptr(mfString)
	if isAutoStartEnabled() {
		autoFlags |= mfChecked
	}
	appendMenuText(menu, autoFlags, cmdAutoStart, "开机自动启动")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuText(menu, mfString, cmdRestart, "重启服务")
	appendMenuText(menu, mfString, cmdStop, "退出服务")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWnd.Call(hwnd)
	procTrackPopupMenu.Call(menu, tpmBottomAlign|tpmLeftAlign|tpmRightButton, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
}

func (c *Controller) handleCommand(id uint16) {
	switch id {
	case cmdStatus:
		openBrowser(c.opt.StatusURL)
	case cmdConfig:
		openBrowser(c.opt.ConfigURL)
	case cmdApproval:
		openBrowser(c.opt.ApprovalURL)
	case cmdViewLogs:
		openLiveLogsWindow()
	case cmdExportDiag:
		if c.opt.OnExportDiag != nil {
			go func() {
				outPath, err := c.opt.OnExportDiag()
				if err != nil {
					c.Notify("导出诊断包失败", err.Error())
					return
				}
				c.Notify("已导出脱敏诊断包", outPath)
			}()
		}
	case cmdCopyMCP:
		if c.opt.MCPURL != "" {
			auth.CopyToClipboard(c.opt.MCPURL)
			c.Notify("Gemini Hands", "已复制 MCP 地址到剪贴板")
		}
	case cmdCopyToken:
		if c.opt.OwnerToken != "" {
			auth.CopyToClipboard(c.opt.OwnerToken)
			c.Notify("Gemini Hands", "已复制主人密码到剪贴板")
		}
	case cmdAutoStart:
		enabled, err := toggleAutoStart()
		if err != nil {
			c.Notify("开机自启设置失败", err.Error())
		} else if enabled {
			c.Notify("Gemini Hands", "已开启开机自动启动（后台静默模式）")
		} else {
			c.Notify("Gemini Hands", "已关闭开机自动启动")
		}
	case cmdRestart:
		if c.opt.OnRestart != nil {
			go c.opt.OnRestart()
		}
	case cmdStop:
		if c.opt.OnStop != nil {
			go c.opt.OnStop()
		}
	}
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeTrayMu.Lock()
	c := activeTray
	activeTrayMu.Unlock()

	switch msg {
	case wmTrayUpdate:
		if c != nil {
			c.applyIcon(nimModify, false)
		}
		return 0
	case wmTrayNotify:
		if c != nil {
			c.applyIcon(nimModify, true)
		}
		return 0
	case wmPowerBroadcast:
		if c != nil && c.opt.OnWake != nil && (wParam == pbtApmResumeAutomatic || wParam == pbtApmResumeSuspend) {
			go func() {
				time.Sleep(3 * time.Second)
				c.opt.OnWake()
			}()
		}
		return 1
	case wmTrayCallback:
		if c != nil {
			switch uint32(lParam) {
			case wmRButtonUp, wmContextMenu:
				c.showMenu(hwnd)
			case wmLButtonDblClk, ninBalloonUserClick:
				c.mu.Lock()
				st := c.state
				c.mu.Unlock()
				if st == StateApproval && c.opt.ApprovalURL != "" {
					openBrowser(c.opt.ApprovalURL)
				} else {
					openBrowser(c.opt.StatusURL)
				}
			}
		}
		return 0
	case wmCommand:
		if c != nil {
			c.handleCommand(uint16(wParam & 0xffff))
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func appendMenuText(menu, flags, id uintptr, label string) {
	p, _ := windows.UTF16PtrFromString(label)
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
}

func copyUTF16(dst []uint16, src string) {
	u := windows.StringToUTF16(src)
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func openBrowser(rawURL string) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return
	}
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	_ = cmd.Start()
}

func openLiveLogsWindow() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	// Open a dedicated visible console window streaming live logs.
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`cmd.exe /C start "Gemini Hands 实时日志" cmd.exe /K ""%s" logs --follow"`, exe),
	}
	_ = cmd.Start()
}

func autoStartPath() string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		return ""
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "GeminiHands.vbs")
}

func isAutoStartEnabled() bool {
	p := autoStartPath()
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

func toggleAutoStart() (bool, error) {
	p := autoStartPath()
	if p == "" {
		return false, fmt.Errorf("未找到 APPDATA 启动目录")
	}
	if _, err := os.Stat(p); err == nil {
		if rmErr := os.Remove(p); rmErr != nil {
			return true, rmErr
		}
		return false, nil
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return false, fmt.Errorf("无法定位当前程序路径")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return false, err
	}
	escaped := strings.ReplaceAll(exe, `"`, `""`)
	vbs := fmt.Sprintf("Set WshShell = CreateObject(\"WScript.Shell\")\r\nWshShell.Run \"\"\"%s\"\" serve\", 0, False\r\n", escaped)
	if err := os.WriteFile(p, []byte(vbs), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// createCircleIcon synthesizes a crisp 16x16 filled circle HICON in memory.
func createCircleIcon(r, g, b byte) uintptr {
	const size = 16
	pixels := make([]byte, size*size*4)
	mask := make([]byte, size*2) // 16 bits per row
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := float64(x) - 7.5
			dy := float64(y) - 7.5
			dist2 := dx*dx + dy*dy
			idx := (y*size + x) * 4
			if dist2 <= 42.0 { // radius ~6.5px
				pixels[idx+0] = b
				pixels[idx+1] = g
				pixels[idx+2] = r
				pixels[idx+3] = 0xff
			} else {
				// Transparent outside circle: set mask bit to 1
				mask[y*2+x/8] |= 1 << uint(7-(x%8))
			}
		}
	}
	hColor, _, _ := procCreateBitmap.Call(size, size, 1, 32, uintptr(unsafe.Pointer(&pixels[0])))
	hMask, _, _ := procCreateBitmap.Call(size, size, 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	if hColor == 0 || hMask == 0 {
		if hColor != 0 {
			procDeleteObject.Call(hColor)
		}
		if hMask != 0 {
			procDeleteObject.Call(hMask)
		}
		return 0
	}
	ii := iconInfo{fIcon: 1, hbmMask: hMask, hbmColor: hColor}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	procDeleteObject.Call(hColor)
	procDeleteObject.Call(hMask)
	return hIcon
}
