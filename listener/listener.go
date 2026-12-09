// Package listener implements TCP callback receivers (回连接收器) for red team
// operations: catch reverse-shell callbacks and OOB connections while the agent
// does other work, and record every session as evidence.
//
// 设计边界（刻意不做）：
//   - 不做交互式 shell 管理器（那是 C2 框架的事，Sliver/Mythic 是集成对象不是
//     竞争对象）。监听器负责「接住连接 + 留证据」；交互式操作由 agent 用 Bash
//     里的 nc/socat 自行完成。
//   - 捕获有上限（每会话 64KB 预览），防止目标把监听器当数据泵灌爆内存。
//   - 端口白名单默认 1024-65535（绑低端口需要 root，服务用户没有；真要 80/443
//     走 hostd 或端口转发）。
//
// 并发模型：每个 listener 一个 accept goroutine + 每连接一个读 goroutine；
// Manager.mu 保护 listeners map。Stop 优雅关闭（关 accept、关全部连接）。
package listener

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// MaxCapturePerSession 是单个会话捕获的字节上限（防灌爆）。
	MaxCapturePerSession = 64 * 1024
	// MaxOutputPerSession 是单个会话完整输出缓存的上限（供 listener_exec 增量
	// 读取）。比 Preview 大，因为交互式命令的输出需要完整回读；仍设上限防止
	// 目标把监听器当数据泵灌爆内存。
	MaxOutputPerSession = 256 * 1024
	// MaxSessionsPerListener 是每个监听器保留的会话上限。监听器按设计对公网开放，
	// 不限量的话一个扫描器就能把会话列表和 goroutine 堆到内存耗尽。
	MaxSessionsPerListener = 2000
	// MaxConcurrentConns 是单个监听器同时处理的连接上限。会话列表有上限但
	// goroutine 没有——扫描器高频回连时每个连接一个读 goroutine 会瞬间堆爆。
	// 超限的连接直接断开（真回连会重试，扫描器不会）。
	MaxConcurrentConns = 512
	// FirstDataTimeout 是连接建立后等待首字节的上限。端口扫描/健康检查/挂连接
	// 只连不发，超过这个时间直接断开，避免空连接长期占用 goroutine。
	// 已发过数据的会话不受此限（反弹 shell 静默是正常的）。
	FirstDataTimeout = 60 * time.Second
	// MinPort/MaxPort 是允许绑定的端口范围。
	MinPort = 1024
	MaxPort = 65535
)

// Session 是一次回连的记录。
type Session struct {
	ID          string    `json:"id"`
	Remote      string    `json:"remote"`
	ConnectedAt time.Time `json:"connected_at"`
	LastActive  time.Time `json:"last_active"`
	BytesIn     int64     `json:"bytes_in"`
	// Preview 是捕获的前 MaxCapturePerSession 字节（UTF-8 容错解码）。
	// 反弹 shell 的初始输出、OOB 请求行、banner 都在这里。
	Preview string `json:"preview"`
	Open    bool   `json:"open"`

	// Output 是会话的完整输出缓存（有界，供 listener_exec 增量读取）。
	// 不序列化：API 只返回 Preview，完整输出按需用 listener_exec 读。
	Output []byte `json:"-"`
	// OutputTotal 是累计写入 Output 的字节数（含被截断丢弃的部分），
	// 供增量读取计算绝对偏移。
	OutputTotal int64 `json:"-"`

	conn net.Conn // 会话超限被淘汰时用它断开，让读 goroutine 自然退出
}

// Listener 是一个运行中的回连接收器。
type Listener struct {
	Name      string     `json:"name"`
	Port      int        `json:"port"`
	StartedAt time.Time  `json:"started_at"`
	Sessions  []*Session `json:"sessions"`

	mu   sync.Mutex
	ln   net.Listener
	ctx  context.Context
	stop context.CancelFunc
	// sem 限制并发读 goroutine 数量（容量 MaxConcurrentConns）。
	sem chan struct{}
	// onSession 在会话首次读到数据时异步回调（带已捕获的 preview），供上层
	// 把「回连已建立」变成事件（写 fact / 登记原语 / 唤醒 planner）。
	onSession func(name string, s Session)
}

// appendSession 记录新连接；会话数达到上限时先淘汰最老的已关闭会话，
// 若全都还开着则淘汰最久未活动的一条并断开它，保证会话列表有界。
func (l *Listener) appendSession(s *Session) {
	var evicted *Session
	l.mu.Lock()
	if len(l.Sessions) >= MaxSessionsPerListener {
		drop := -1
		for i := range l.Sessions {
			if !l.Sessions[i].Open {
				drop = i
				break
			}
		}
		if drop < 0 {
			// 全都还开着：淘汰最久未活动的一条（不是最老的——最老的可能是
			// 正在用的反弹 shell，而刚连上还没发数据的 LastActive 已初始化为
			// 连接时间，不会被误判为最久未活动）。
			drop = 0
			for i := 1; i < len(l.Sessions); i++ {
				if l.Sessions[i].LastActive.Before(l.Sessions[drop].LastActive) {
					drop = i
				}
			}
		}
		evicted = l.Sessions[drop]
		l.Sessions = append(l.Sessions[:drop], l.Sessions[drop+1:]...)
	}
	l.Sessions = append(l.Sessions, s)
	l.mu.Unlock()
	if evicted != nil && evicted.conn != nil {
		_ = evicted.conn.Close()
	}
}

// Snapshot 返回会话列表的拷贝（按连接时间倒序，最新的在前）。
func (l *Listener) Snapshot() []Session {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Session, 0, len(l.Sessions))
	for i := len(l.Sessions) - 1; i >= 0; i-- {
		out = append(out, *l.Sessions[i])
	}
	return out
}

// Manager 管理全部监听器（进程级单例，由 server 持有）。
type Manager struct {
	mu        sync.Mutex
	listeners map[string]*Listener
	onSession func(name string, s Session)
}

// NewManager 构造。
func NewManager() *Manager {
	return &Manager{listeners: map[string]*Listener{}}
}

// SetOnSession 安装「会话首次读到数据」的回调。对已存在的监听器同样生效。
// 回调在独立 goroutine 里执行，不阻塞 accept/读循环。
func (m *Manager) SetOnSession(fn func(name string, s Session)) {
	m.mu.Lock()
	m.onSession = fn
	for _, l := range m.listeners {
		l.mu.Lock()
		l.onSession = fn
		l.mu.Unlock()
	}
	m.mu.Unlock()
}

// validateName 校验监听器名（防路径类注入，只是个键）。
func validateName(name string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("名称须为 1-64 字符")
	}
	for _, r := range name {
		ok := r == '-' || r == '_' || r == '.' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !ok {
			return fmt.Errorf("名称只允许字母数字与 -_.")
		}
	}
	return nil
}

// Start 起一个监听器。端口必须在 MinPort-MaxPort；同名已存在则报错。
func (m *Manager) Start(name string, port int) (*Listener, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if port < MinPort || port > MaxPort {
		return nil, fmt.Errorf("端口须在 %d-%d（低端口需要特权，走端口转发）", MinPort, MaxPort)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.listeners[name]; ok {
		return nil, fmt.Errorf("监听器 %q 已存在", name)
	}
	// 不同监听器抢同一端口在 net.Listen 处自然失败，无需额外查重。
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, fmt.Errorf("绑定 :%d 失败: %w", port, err)
	}
	ctx, stop := context.WithCancel(context.Background())
	l := &Listener{Name: name, Port: port, StartedAt: time.Now(), ln: ln, ctx: ctx, stop: stop, sem: make(chan struct{}, MaxConcurrentConns), onSession: m.onSession}
	m.listeners[name] = l
	go l.acceptLoop()
	return l, nil
}

// acceptLoop 接受回连，每个连接一个读 goroutine（受 sem 限流）。
func (l *Listener) acceptLoop() {
	if l.sem == nil {
		// 兜底：直接构造 Listener（测试/内部）未初始化 sem 时补上，
		// 否则 nil channel 的 select 永远走 default，所有连接都会被断开。
		l.sem = make(chan struct{}, MaxConcurrentConns)
	}
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			return // 监听器已关闭
		}
		if l.ctx.Err() != nil {
			_ = conn.Close()
			return
		}
		select {
		case l.sem <- struct{}{}:
			go func() {
				defer func() { <-l.sem }()
				l.handleConn(conn)
			}()
		default:
			// 并发连接已满：直接断开，防止扫描器把 goroutine 堆爆。
			_ = conn.Close()
		}
	}
}

// sessionSeq 给会话 ID 加单调序号：UnixNano 在并发 accept 下可能撞值
// （Windows 时钟粒度），撞了会让前端 key / 日志关联串号。
var sessionSeq atomic.Uint64

// handleConn 捕获一个会话：远端地址、时间、有界预览。连接保持打开（回连的
// shell/banner 通常保持连接），远端关闭或监听器停止时收尾。
func (l *Listener) handleConn(conn net.Conn) {
	now := time.Now()
	s := &Session{
		ID:          fmt.Sprintf("%d-%d", now.UnixNano(), sessionSeq.Add(1)),
		Remote:      conn.RemoteAddr().String(),
		ConnectedAt: now,
		LastActive:  now,
		Open:        true,
		conn:        conn,
	}
	l.appendSession(s)
	defer func() {
		// 字段写入必须与 Snapshot 的读取同锁，否则悬空读（-race 会报）。
		l.mu.Lock()
		s.Open = false
		l.mu.Unlock()
		_ = conn.Close()
	}()
	buf := make([]byte, 4096)
	var captured int
	notified := false
	for {
		if l.ctx.Err() != nil {
			return
		}
		// 连接建立后迟迟不发数据（端口扫描/健康检查/挂连接）在首数据超时后
		// 直接断开，避免空连接长期占用 goroutine。已发过数据的会话不受限。
		if !notified && time.Since(now) > FirstDataTimeout {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := conn.Read(buf)
		if n > 0 {
			l.mu.Lock()
			s.LastActive = time.Now()
			s.BytesIn += int64(n)
			if captured < MaxCapturePerSession {
				take := n
				if captured+take > MaxCapturePerSession {
					take = MaxCapturePerSession - captured
					// 避免把多字节 UTF-8 字符截成半个：回退到最近的 rune 起始字节。
					for take > 0 && take < n && !utf8.RuneStart(buf[take]) {
						take--
					}
				}
				s.Preview += string(buf[:take])
				// 丢弃非可打印垃圾的粗处理交给序列化端（JSON 会转义），这里不洗。
				captured += take
			}
			// 完整输出缓存（有界）：供 listener_exec 增量读取。
			if len(s.Output) < MaxOutputPerSession {
				take := n
				if len(s.Output)+take > MaxOutputPerSession {
					take = MaxOutputPerSession - len(s.Output)
				}
				s.Output = append(s.Output, buf[:take]...)
			}
			s.OutputTotal += int64(n)
			// 首次读到数据时把「回连已建立」变成事件（带 banner/preview）。
			// 在锁内拷贝快照，避免与后续读并发写字段。
			var cb func(string, Session)
			var snap Session
			if !notified {
				notified = true
				cb = l.onSession
				snap = *s
			}
			l.mu.Unlock()
			if cb != nil {
				go func() {
					// 回调 panic 不能拖垮整个进程（goroutine panic 会 crash）。
					defer func() { _ = recover() }()
					cb(l.Name, snap)
				}()
			}
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue // 读超时不是关闭：回连 shell 可能长时间静默
			}
			return // 远端关闭
		}
	}
}

// Stop 停一个监听器并返回它的最终会话快照。
func (m *Manager) Stop(name string) ([]Session, error) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("监听器 %q 不存在", name)
	}
	delete(m.listeners, name)
	m.mu.Unlock()
	l.stop()
	_ = l.ln.Close()
	// 主动关闭全部已建立连接：读 goroutine 阻塞在 conn.Read 上，只 cancel ctx
	// 要等 2s 读超时才退出，Stop 返回的快照会残留 Open=true。关连接让 Read
	// 立即返回，defer 才能及时把 Open 置 false。
	l.mu.Lock()
	for _, s := range l.Sessions {
		if s.conn != nil {
			_ = s.conn.Close()
		}
	}
	l.mu.Unlock()
	// 有界等待读 goroutine 收尾（最多 2s，与读 deadline 对齐），替代固定 sleep。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if l.allClosed() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return l.Snapshot(), nil
}

// allClosed 报告是否所有会话都已收尾（Open=false）。
func (l *Listener) allClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.Open {
			return false
		}
	}
	return true
}

// StopAll 停止全部监听器（进程关闭时调用），返回各监听器的最终快照。
// 幂等：已停止的名字不在 map 里，Stop 返回错误被忽略。
func (m *Manager) StopAll() map[string][]Session {
	m.mu.Lock()
	names := make([]string, 0, len(m.listeners))
	for name := range m.listeners {
		names = append(names, name)
	}
	m.mu.Unlock()
	out := make(map[string][]Session, len(names))
	for _, name := range names {
		if sessions, err := m.Stop(name); err == nil {
			out[name] = sessions
		}
	}
	return out
}

// Get 返回一个监听器的会话快照。
func (m *Manager) Get(name string) ([]Session, bool) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return l.Snapshot(), true
}

// sessionConn 返回指定会话的连接引用（只读，连接初始化后不变）。
func (m *Manager) sessionConn(name, sessionID string) (net.Conn, error) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("监听器 %q 不存在", name)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.ID == sessionID {
			if s.conn == nil {
				return nil, fmt.Errorf("会话 %q 无连接", sessionID)
			}
			return s.conn, nil
		}
	}
	return nil, fmt.Errorf("会话 %q 不存在", sessionID)
}

// Send 向指定会话写入数据（反弹 shell 交互：发命令）。写超时 5s，避免对端
// 不读时把调用方挂死。
func (m *Manager) Send(name, sessionID string, data []byte) (int, error) {
	conn, err := m.sessionConn(name, sessionID)
	if err != nil {
		return 0, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetWriteDeadline(time.Time{})
	return conn.Write(data)
}

// ReadOutput 返回会话自 offset 起的新增输出。offset 是 OutputTotal 的绝对偏移；
// 返回的 next 是下次读取应传的 offset。offset 太老（已被缓存上限截断）时从
// 缓存起点开始。
func (m *Manager) ReadOutput(name, sessionID string, offset int64) ([]byte, int64, error) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return nil, offset, fmt.Errorf("监听器 %q 不存在", name)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.ID != sessionID {
			continue
		}
		base := s.OutputTotal - int64(len(s.Output))
		if offset < base {
			offset = base
		}
		if offset > s.OutputTotal {
			offset = s.OutputTotal
		}
		start := offset - base
		out := append([]byte(nil), s.Output[start:]...)
		return out, s.OutputTotal, nil
	}
	return nil, offset, fmt.Errorf("会话 %q 不存在", sessionID)
}

// OutputOffset 返回会话当前的输出总量（listener_exec 发送命令前记录起点用）。
func (m *Manager) OutputOffset(name, sessionID string) (int64, error) {
	m.mu.Lock()
	l, ok := m.listeners[name]
	m.mu.Unlock()
	if !ok {
		return 0, fmt.Errorf("监听器 %q 不存在", name)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.Sessions {
		if s.ID == sessionID {
			return s.OutputTotal, nil
		}
	}
	return 0, fmt.Errorf("会话 %q 不存在", sessionID)
}

// List 返回全部运行中的监听器（按名字排序）。
func (m *Manager) List() []*Listener {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Listener, 0, len(m.listeners))
	for _, l := range m.listeners {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
