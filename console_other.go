//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// stdinIsConsole 判断标准输入是否是终端（被管道 / 重定向时为 false）。
func stdinIsConsole() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// keyMode 在非 Windows 下不做终端模式切换（复选框界面会退化为逐行输入编号）。
func keyMode() (func(), error) { return func() {}, nil }

// enableVT 在非 Windows 终端默认按 ANSI 处理。
func enableVT() bool { return true }

// readKey 在非 Windows 上退化为读一整行：留空 = 确认，q = 取消，其余当作编号。
func readKey() (string, error) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "enter", nil
	}
	if line == "q" || line == "Q" {
		return "esc", nil
	}
	return "line:" + line, nil
}

// waitAnyKey 等待用户按键后退出。
// 若标准输入不是终端（被重定向 / 管道 / 脚本调用），直接返回，避免卡住。
func waitAnyKey() {
	if !stdinIsConsole() {
		return
	}
	fmt.Print("\n按任意键退出 ...")
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
}
