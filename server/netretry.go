package server

import (
	"context"
	"errors"
	"log"
	"net"
	"sync"
	"syscall"
	"time"
)

// maxNetRetry 是「瞬时基础设施故障」意图的最大自动重开次数。
//
// 超过这个次数说明 LLM 端点不是短暂抖动，而是持续不可用（key 失效、域名被墙、
// 服务下线）。继续重开只会无限烧 token，所以停在普通 blocked，交给操作者处理。
const maxNetRetry = 5

// netRetryMinAge 是重开前的退避窗口：DNS 还没恢复就立刻重跑会形成快速失败循环。
const netRetryMinAge = 3 * time.Minute

// netRetryTick 是巡检间隔。
const netRetryTick = 2 * time.Minute

// startNetRetryLoopOnce 保证全进程只有一个瞬时故障巡检协程。
var startNetRetryLoopOnce sync.Once

// isTransientInfraError 判断 run 的失败是否属于「瞬时基础设施故障」——即
// 连不上 LLM 端点，而不是这个方向打不动。
//
// 只认 DNS 解析失败与连接层错误（拒绝/重置/不可达）。刻意**不含**超时：
// 超时可能是 worker 自己的墙钟（走 exhausted 路径），重开只会重复烧一轮。
// 也排除 context.Canceled——那是用户暂停/删除/服务停止，不是故障。
func isTransientInfraError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH)
}

// startNetRetryLoop 每 netRetryTick 扫一次「因瞬时网络故障 blocked」的意图并重开。
// 全进程一个，跟随引擎 ctx 退出。
func (e *Engine) startNetRetryLoop(ctx context.Context) {
	t := time.NewTicker(netRetryTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pg := e.m.pg
			if pg == nil {
				continue
			}
			n, err := pg.ReopenTransientBlockedIntents(maxNetRetry, netRetryMinAge)
			if err != nil {
				log.Printf("[netretry] 重开瞬时故障意图失败: %v", err)
				continue
			}
			if n == 0 {
				continue
			}
			log.Printf("[netretry] 重开 %d 条因瞬时网络故障 blocked 的意图", n)
			// 唤醒所有活跃任务的 planner/worker，让它们立刻领取重开的意图。
			e.started.Range(func(k, _ any) bool {
				id, ok := k.(string)
				if !ok {
					return true
				}
				if t, ok := e.m.Task(id); ok && t != nil {
					t.Notify()
				}
				return true
			})
		}
	}
}
