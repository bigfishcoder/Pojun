package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// TestIsTransientInfraError 锁住「哪些 run 失败该自动重开」的判定。
//
// 判错的代价是双向的：把方向性失败误判成瞬时故障 → 无限重试烧 token；
// 把瞬时故障误判成方向性失败 → 意图永久卡死、任务看着完成实则漏测
// （实测 3 条意图因 DNS 故障从上午卡到下午）。
func TestIsTransientInfraError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"DNS 解析失败", &net.DNSError{Err: "no such host", Name: "a6api666.top"}, true},
		{"DNS 被包装", fmt.Errorf("LLM 调用失败: %w", &net.DNSError{Err: "no such host", Name: "x"}), true},
		{"连接被拒", &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}, true},
		{"连接重置", &net.OpError{Op: "read", Err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}}, true},
		{"主机不可达", &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH}}, true},
		{"用户取消", context.Canceled, false},
		{"包装的用户取消", fmt.Errorf("run: %w", context.Canceled), false},
		{"普通工具错误", errors.New("grep: no match"), false},
		{"超时不重开", &net.OpError{Op: "dial", Err: &timeoutErr{}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isTransientInfraError(c.err); got != c.want {
				t.Fatalf("isTransientInfraError(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// timeoutErr 模拟一个只实现 Timeout() 的网络错误（不是 DNS/连接拒绝）。
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }
