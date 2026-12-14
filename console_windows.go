//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode   = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode   = kernel32.NewProc("SetConsoleMode")
	procReadConsoleInput = kernel32.NewProc("ReadConsoleInputW")
)

const (
	enableLineInput           = 0x0002
	enableEchoInput           = 0x0004
	enableVirtualTerminalProc = 0x0004 // 输出方向：允许解析 ANSI 转义（清屏 / 移动光标）
)

// stdinIsConsole 判断标准输入是否是控制台（被管道 / 重定向时为 false）。
func stdinIsConsole() bool {
	var mode uint32
	ret, _, _ := procGetConsoleMode.Call(uintptr(syscall.Handle(os.Stdin.Fd())), uintptr(unsafe.Pointer(&mode)))
	return ret != 0
}

// keyMode 关闭行输入与回显，返回恢复函数。读完按键后必须恢复，
// 否则后面的行输入（比如首次运行的代理询问）会读不到回车。
func keyMode() (func(), error) {
	if !stdinIsConsole() {
		return nil, errors.New("标准输入不是控制台")
	}
	handle := syscall.Handle(os.Stdin.Fd())
	var mode uint32
	if ret, _, err := procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&mode))); ret == 0 {
		return nil, err
	}
	raw := mode &^ (enableLineInput | enableEchoInput)
	procSetConsoleMode.Call(uintptr(handle), uintptr(raw))
	return func() { procSetConsoleMode.Call(uintptr(handle), uintptr(mode)) }, nil
}

// enableVT 尝试为输出打开 ANSI 转义解析，返回是否可用（不可用时界面退化为滚动重印）。
func enableVT() bool {
	handle := syscall.Handle(os.Stdout.Fd())
	var mode uint32
	if ret, _, _ := procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&mode))); ret == 0 {
		return false
	}
	if mode&enableVirtualTerminalProc != 0 {
		return true
	}
	ret, _, _ := procSetConsoleMode.Call(uintptr(handle), uintptr(mode|enableVirtualTerminalProc))
	return ret != 0
}

// keyInputRecord 对应 Win32 的 INPUT_RECORD（20 字节：类型 2 + 对齐 2 + 事件 16）。
type keyInputRecord struct {
	EventType uint16
	_         uint16
	Event     [16]byte
}

// readKey 读一个按键，返回 up / down / space / enter / esc / all / none / quit / other。
func readKey() (string, error) {
	handle := syscall.Handle(os.Stdin.Fd())
	for {
		var rec keyInputRecord
		var n uint32
		ret, _, err := procReadConsoleInput.Call(
			uintptr(handle), uintptr(unsafe.Pointer(&rec)), 1, uintptr(unsafe.Pointer(&n)))
		if ret == 0 {
			return "", err
		}
		if n == 0 || rec.EventType != 0x0001 { // 只处理 KEY_EVENT
			continue
		}
		if *(*int32)(unsafe.Pointer(&rec.Event[0])) == 0 { // 只处理按下，忽略抬起
			continue
		}
		vk := *(*uint16)(unsafe.Pointer(&rec.Event[6]))
		ctrl := *(*uint32)(unsafe.Pointer(&rec.Event[12]))
		switch vk {
		case 0x26: // ↑
			return "up", nil
		case 0x28: // ↓
			return "down", nil
		case 0x20: // 空格
			return "space", nil
		case 0x0D: // 回车
			return "enter", nil
		case 0x1B: // Esc
			return "esc", nil
		case 0x41: // A
			return "all", nil
		case 0x4E: // N
			return "none", nil
		case 0x43: // Ctrl+C
			if ctrl&0x0008 != 0 {
				return "quit", nil
			}
			return "other", nil
		}
		return "other", nil
	}
}

// waitAnyKey 等待用户按下任意一个键（不需要回车）。
// 双击 exe 运行时窗口会在程序结束后立刻关闭，必须停在这里让用户看清结果。
// 若标准输入不是控制台（被重定向 / 管道 / 脚本调用），直接返回，避免卡住。
func waitAnyKey() {
	if !stdinIsConsole() {
		return
	}

	fmt.Print("\n按任意键退出 ...")

	restore, err := keyMode()
	if err != nil {
		return
	}
	defer restore()
	_, _ = readKey()
}
