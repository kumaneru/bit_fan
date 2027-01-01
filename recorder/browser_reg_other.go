//go:build !windows

package recorder

// FindRegistryBrowser 非 Windows 平台没有注册表可查。
func FindRegistryBrowser() (path, name string) { return "", "" }
