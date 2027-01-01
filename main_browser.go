package main

import (
	"fmt"
	"os"
	"strings"

	"bit_fan/dal"
	"bit_fan/recorder"
)

// browserStateKey 是已记录可用浏览器路径在 sync_state 里的键。
const browserStateKey = "browser_path"

// ensureBrowser 在可能启动录制时解析录制用浏览器：
//   - --browser 显式指定优先（不存在时直接声明并返回空）；
//   - 有记录且仍在原位：静默复用；
//   - 记录不在原位或从未记录：先搜常见安装路径，找不到则声明并查注册表（Windows），
//     找到后记录路径；都找不到立即声明没有可用浏览器。
//
// 返回空串表示本次无法使用浏览器录制。
func ensureBrowser(gf globalFlags) string {
	if p := strings.TrimSpace(gf.browser); p != "" {
		if browserFileExists(p) {
			return p
		}
		fmt.Printf("[warn] 指定的浏览器不存在：%s\n", p)
		return ""
	}

	saved, ok, err := dal.GetState(browserStateKey)
	if err != nil {
		fmt.Printf("[warn] 读取已记录的浏览器路径失败: %v\n", err)
	}
	saved = strings.TrimSpace(saved)
	rediscovering := false
	if ok && saved != "" {
		if browserFileExists(saved) {
			return saved
		}
		rediscovering = true
		fmt.Printf("记录的浏览器不在原位（%s），重新查找可用浏览器 ...\n", saved)
	}

	// 1) 常见安装路径（硬路径）
	if p, _ := recorder.FindStandardBrowser(); p != "" {
		saveBrowserPath(p)
		if rediscovering {
			fmt.Printf("已重新找到可用浏览器：%s\n", p)
		}
		return p
	}

	// 2) 常见路径找不到：声明后查注册表（Windows）
	fmt.Println("常见安装路径找不到可用浏览器，将查询注册表查找 ...")
	if p, _ := recorder.FindRegistryBrowser(); p != "" {
		saveBrowserPath(p)
		fmt.Printf("已通过注册表找到可用浏览器：%s\n", p)
		return p
	}

	fmt.Println("[warn] 找不到可用浏览器（Microsoft Edge / Google Chrome），录制功能不可用")
	if saved != "" {
		_ = dal.SetState(browserStateKey, "")
	}
	return ""
}

func saveBrowserPath(p string) {
	if err := dal.SetState(browserStateKey, p); err != nil {
		fmt.Printf("[warn] 记录浏览器路径失败: %v\n", err)
	}
}

func browserFileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}
