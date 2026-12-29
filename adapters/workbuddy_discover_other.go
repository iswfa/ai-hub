//go:build !windows

package adapters

// wbSystemCandidatePaths 在非 Windows 平台没有可用的 WorkBuddy 客户端安装发现来源。
func wbSystemCandidatePaths() []string { return nil }
