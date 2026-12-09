package server

// Windows 测试环境下 bash 是否可用的判定。与 agent/bash_env_test.go 同口径：
// 本机 LookPath("bash") 命中的是 WSL，它读不了 C:\... 路径；涉及把 Windows
// 临时路径交给 bash 执行的端到端测试必须跳过，否则是环境假失败。

import (
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	srvBashUsableOnce sync.Once
	srvBashUsableVal  bool
)

func serverBashUsableForWindowsPaths() bool {
	srvBashUsableOnce.Do(func() {
		if runtime.GOOS != "windows" {
			srvBashUsableVal = true
			return
		}
		bash, err := exec.LookPath("bash")
		if err != nil {
			srvBashUsableVal = false
			return
		}
		out, err := exec.Command(bash, "-c", "uname -s").Output()
		if err != nil {
			srvBashUsableVal = false
			return
		}
		srvBashUsableVal = !strings.HasPrefix(strings.TrimSpace(string(out)), "Linux")
	})
	return srvBashUsableVal
}

func requireBashForServerWindowsPaths(t *testing.T) {
	t.Helper()
	if !serverBashUsableForWindowsPaths() {
		t.Skip("当前 bash 是 WSL（无法访问 Windows 路径）；本测试需要 Git Bash / MSYS2 或 Linux")
	}
}
