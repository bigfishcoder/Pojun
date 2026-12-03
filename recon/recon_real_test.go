package recon

// 用真实命令输出做验收：样本由 collect.sh 在 WSL 里采集，避免手写样本
// 掩盖解析器对真实 locale/格式的适配问题。

import (
	"os"
	"strings"
	"testing"
)

func readSample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Skipf("样本缺失 %s: %v", name, err)
	}
	return string(b)
}

func TestParseNICsReal(t *testing.T) {
	nics := ParseNICsAuto(readSample(t, "ip_addr.txt"))
	if len(nics) == 0 {
		t.Fatal("未解析出任何网卡")
	}
	var found bool
	for _, n := range nics {
		if n.IP == "172.31.10.32" {
			found = true
			if n.Prefix != 20 {
				t.Fatalf("前缀应 20，实际 %d", n.Prefix)
			}
		}
	}
	if !found {
		t.Fatalf("未解析到 eth0 的 172.31.10.32，实际 %+v", nics)
	}
}

func TestParseRoutesReal(t *testing.T) {
	routes := ParseRoutesAuto(readSample(t, "ip_route.txt"))
	if len(routes) < 3 {
		t.Fatalf("路由数应 >=3，实际 %d: %+v", len(routes), routes)
	}
	var def int
	for _, r := range routes {
		if r.Dest == "default" {
			def++
			if r.Via != "172.31.0.1" {
				t.Fatalf("默认路由网关错误: %+v", r)
			}
		}
		// 本机样本里的非默认路由都是 proto kernel + scope link（内核直连路由），
		// 不是管理员手配的静态路由，IsStatic 必须为 false。
		if r.Dest != "default" && r.IsStatic {
			t.Fatalf("直连路由不应判为静态: %+v", r)
		}
	}
	if def != 1 {
		t.Fatalf("默认路由应 1 条，实际 %d", def)
	}
}

// TestParseStaticRoute 用 `ip route add` 形态的输出验证静态路由识别：
// 带 via + 不带 scope link / proto kernel 的非默认路由 = 管理员手配。
func TestParseStaticRoute(t *testing.T) {
	text := `default via 172.31.0.1 dev eth0 proto kernel onlink
10.10.0.0/16 via 172.31.0.1 dev eth0 proto static
172.31.0.0/20 dev eth0 proto kernel scope link src 172.31.10.32
192.168.50.0/24 via 172.31.0.254 dev eth0 proto static metric 100`
	routes := ParseIPRoute(text)
	if len(routes) != 4 {
		t.Fatalf("应解析 4 条，实际 %d: %+v", len(routes), routes)
	}
	var static []Route
	for _, r := range routes {
		if r.IsStatic {
			static = append(static, r)
		}
	}
	if len(static) != 2 {
		t.Fatalf("应识别 2 条静态路由，实际 %d: %+v", len(static), routes)
	}
	for _, r := range static {
		if r.Via == "" {
			t.Fatalf("静态路由应带网关: %+v", r)
		}
	}
}

func TestParseConnReal(t *testing.T) {
	lsn, peers := ParseConnTable(readSample(t, "ss_an.txt"))
	if len(lsn) == 0 && len(peers) == 0 {
		t.Fatal("ss 输出未解析出监听或对端")
	}
}

func TestParseHostsReal(t *testing.T) {
	entries := ParseHosts(readSample(t, "hosts.txt"))
	if len(entries) == 0 {
		t.Skip("本机 hosts 无有效条目")
	}
	for _, e := range entries {
		if e.IP == "" || len(e.Names) == 0 {
			t.Fatalf("条目残缺: %+v", e)
		}
	}
}

func TestInferReal(t *testing.T) {
	var rep ReconReport
	rep.NICs = ParseNICsAuto(readSample(t, "ip_addr.txt"))
	rep.Routes = ParseRoutesAuto(readSample(t, "ip_route.txt"))
	rep.Neighbors = ParseNeighbors(readSample(t, "ip_neigh.txt"))
	inf := Infer(&rep)
	if len(inf) == 0 {
		t.Fatalf("应至少给出多网卡推断，实际空")
	}
	var hasMulti bool
	for _, i := range inf {
		if i.Kind == "multi_nic" {
			hasMulti = true
		}
	}
	if !hasMulti {
		t.Fatalf("样本有 docker0+eth0 两张非回环网卡，应产出 multi_nic 推断: %+v", inf)
	}
}

// TestInferStaticRoute 用手工构造的静态路由验证推断：管理员显式配置的
// 静态路由指向的网段通常有业务价值，是横向首选。
func TestInferStaticRoute(t *testing.T) {
	var rep ReconReport
	rep.Routes = ParseIPRoute(`default via 172.31.0.1 dev eth0
10.10.0.0/16 via 172.31.0.1 dev eth0 proto static`)
	inf := Infer(&rep)
	var found bool
	for _, i := range inf {
		if i.Kind == "static_route" {
			found = true
			if !strings.Contains(i.Summary+i.Detail, "10.10.0.0/16") {
				t.Fatalf("静态路由推断应带网段: %+v", i)
			}
		}
	}
	if !found {
		t.Fatalf("应产出 static_route 推断: %+v", inf)
	}
}
