package agent

// Windows 测试环境下的 bash 可用性判定。
//
// 背景：本机 `exec.LookPath("bash")` 命中的是 WSL 的 C:\Windows\System32\bash.exe。
// WSL 的 bash 看不到 Windows 路径（`C:\Users\...` 会被当成字面量，报
// "No such file or directory"），因此所有「把 Windows 临时目录里的脚本交给 bash
// 执行」的测试在 Windows 上必然失败——这不是被测代码的问题。
//
// 判定口径：Windows 上只有 Git Bash / MSYS2 这类原生 Windows bash 才能正确
// 处理 Windows 路径。用 `bash -c 'uname -s'` 的输出区分：WSL 返回 Linux，
// Git Bash 返回 MINGW*/MSYS*。非 Windows 平台一律视为可用。

import (
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	bashUsableOnce sync.Once
	bashUsableVal  bool
)

// bashUsableForWindowsPaths 报告当前 bash 能否直接执行 Windows 路径。
func bashUsableForWindowsPaths() bool {
	bashUsableOnce.Do(func() {
		if runtime.GOOS != "windows" {
			bashUsableVal = true
			return
		}
		bash, err := exec.LookPath("bash")
		if err != nil {
			bashUsableVal = false
			return
		}
		out, err := exec.Command(bash, "-c", "uname -s").Output()
		if err != nil {
			bashUsableVal = false
			return
		}
		kernel := strings.TrimSpace(string(out))
		// WSL 的 uname 是 Linux；Git Bash / MSYS2 是 MINGW64_NT-* / MSYS_NT-*。
		bashUsableVal = !strings.HasPrefix(kernel, "Linux")
	})
	return bashUsableVal
}

// requireBashForWindowsPaths 在 bash 无法处理 Windows 路径时跳过测试。
// 用于「把 t.TempDir() 里的脚本/路径交给 bash 执行」的端到端测试。
func requireBashForWindowsPaths(t *testing.T) {
	t.Helper()
	if !bashUsableForWindowsPaths() {
		t.Skip("当前 bash 是 WSL（无法访问 Windows 路径）；本测试需要 Git Bash / MSYS2 或 Linux")
	}
}
