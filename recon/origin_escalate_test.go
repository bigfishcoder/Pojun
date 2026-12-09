package recon

// 源站回溯与提权判定的纯函数单测：样本全部手写，覆盖真实命令输出的边界形态。
// 两条最重要：NOPASSWD 的 sudo 行必须被识别（历史缺陷按错分组取标签，全漏），
// CDN 段判定必须能区分「CDN 前置」与「直连源站」。

import "testing"

func TestAnalyzeOriginDirectResolve(t *testing.T) {
	rep := AnalyzeOrigin("shop.example.com", []string{"203.0.113.10"}, "", nil, nil, nil)
	if rep.BehindCDN {
		t.Fatalf("非 CDN 段解析不应判为前置 CDN，证据 %v", rep.CDNEvidence)
	}
	if len(rep.Candidates) != 1 || rep.Candidates[0].Strength != "strong" {
		t.Fatalf("直连解析应产出 1 条 strong 候选，实际 %+v", rep.Candidates)
	}
	if len(rep.NextSteps) == 0 {
		t.Fatal("应给出下一步命令")
	}
}

func TestAnalyzeOriginBehindCloudflare(t *testing.T) {
	rep := AnalyzeOrigin("gang.example.com",
		[]string{"104.21.5.6"}, // Cloudflare 段内
		"HTTP/1.1 200 OK\r\ncf-ray: 8a1b2c3d\r\nserver: cloudflare\r\n",
		map[string][]string{
			"mail.gang.example.com": {"198.51.100.7"}, // 非 CDN → 源站泄露
			"cdn.gang.example.com":  {"104.16.1.2"},   // CDN 段 → 不算候选
		}, nil, nil)
	if !rep.BehindCDN {
		t.Fatal("解析落 Cloudflare 段 + cf-ray 头，应判为前置 CDN")
	}
	if rep.CDNVendor != "cloudflare" {
		t.Fatalf("厂商应识别为 cloudflare，实际 %q", rep.CDNVendor)
	}
	var leak bool
	for _, c := range rep.Candidates {
		if c.IP == "198.51.100.7" && c.Evidence == "direct_sub" && c.Strength == "strong" {
			leak = true
		}
		if c.IP == "104.16.1.2" {
			t.Fatalf("CDN 段内的子域 IP 不应作为源站候选：%+v", c)
		}
	}
	if !leak {
		t.Fatalf("mail 子域的非 CDN IP 应作为 strong 源站候选，实际 %+v", rep.Candidates)
	}
}

func TestAnalyzeOriginHistoryDNS(t *testing.T) {
	rep := AnalyzeOrigin("t.example.com", []string{"172.64.80.1"}, "server: cloudflare",
		nil, nil, []string{"198.51.100.99", "151.101.1.1"})
	var hist bool
	for _, c := range rep.Candidates {
		if c.IP == "198.51.100.99" && c.Evidence == "history_dns" {
			hist = true
		}
		if c.IP == "151.101.1.1" {
			t.Fatalf("Fastly 段的历史 IP 不应进候选：%+v", c)
		}
	}
	if !hist {
		t.Fatalf("历史 DNS 里非 CDN 的 IP 应进候选，实际 %+v", rep.Candidates)
	}
}

func TestAnalyzePrivilegeSudoNOPASSWD(t *testing.T) {
	// 这是历史缺陷的回归用例：NOPASSWD 标签在分组 m[2]，按 m[3] 判会把整条漏掉。
	rep := AnalyzePrivilege(PrivInput{
		IDOutput: "uid=1001(www) gid=1001(www) groups=1001(www)",
		SudoList: "Matching Defaults entries for www on host:\n" +
			"    env_reset\n\n" +
			"User www may run the following commands on host:\n" +
			"    (root) NOPASSWD: /usr/bin/vim\n",
	})
	if len(rep.Paths) == 0 {
		t.Fatal("NOPASSWD sudo 行必须被识别为提权路径")
	}
	p := rep.Paths[0]
	if p.ID != "sudo_nopasswd" {
		t.Fatalf("首条应为 sudo_nopasswd，实际 %s", p.ID)
	}
	if p.Evidence[0] == "" || len(p.Commands) == 0 {
		t.Fatalf("应带证据行与可执行命令：%+v", p)
	}
}

func TestAnalyzePrivilegeDockerSock(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{
		IDOutput:   "uid=1001(www) gid=999(docker)",
		DockerSock: "srw-rw---- 1 root docker 0 Dec 10 00:00 /var/run/docker.sock",
	})
	if len(rep.Paths) == 0 || rep.Paths[0].ID != "docker_sock" {
		t.Fatalf("docker.sock 可访问应排第一，实际 %+v", rep.Paths)
	}
	if rep.Paths[0].Reliable != "high" {
		t.Fatalf("docker.sock 路径可靠度应为 high")
	}
}

func TestAnalyzePrivilegeRootShortCircuit(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{IDOutput: "uid=0(root) gid=0(root) groups=0(root)"})
	if !rep.IsRoot {
		t.Fatal("uid=0 应判定为 root")
	}
	if rep.User != "root" {
		t.Fatalf("用户名解析应得 root，实际 %q", rep.User)
	}
	if rep.NextBest == "" {
		t.Fatal("root 时应直接给出下一步（横向）")
	}
}

func TestAnalyzePrivilegeLaterals(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{
		IDOutput:    "uid=1001(www)",
		SSHKeys:     "-----BEGIN RSA PRIVATE KEY-----\nMIIEow...\n-----END RSA PRIVATE KEY-----",
		ConfigFiles: "db_host=10.0.0.5\ndb_password=S3cret!\n",
	})
	var key, cred bool
	for _, l := range rep.Laterals {
		if l.Kind == "ssh_key" {
			key = true
		}
		if l.Kind == "config" {
			cred = true
		}
	}
	if !key {
		t.Fatalf("SSH 私钥应作为横向线索，实际 %+v", rep.Laterals)
	}
	if !cred {
		t.Fatalf("配置里的口令应作为横向线索，实际 %+v", rep.Laterals)
	}
}

func TestScanSUIDAndCaps(t *testing.T) {
	suid := scanSUID("-rwsr-xr-x 1 root root 16728 /usr/bin/find\n-rwsr-xr-x 1 root root 1000 /usr/bin/passwd\n")
	if len(suid) != 2 {
		t.Fatalf("应命中 find 与 passwd 两条 SUID，实际 %+v", suid)
	}
	caps := scanCaps("/usr/bin/python3 = cap_setuid+ep\n/usr/bin/ping = cap_net_raw+ep\n")
	if len(caps) != 2 {
		t.Fatalf("应命中两条危险 capabilities，实际 %+v", caps)
	}
}

func TestKernelExploitMatch(t *testing.T) {
	for _, kv := range []string{"5.15.0", "4.15.0", "3.10.0"} {
		if _, ok := kernelExploit(kv); !ok {
			t.Fatalf("内核 %s 应命中公开提权漏洞", kv)
		}
	}
	if _, ok := kernelExploit("6.5.0"); ok {
		t.Fatal("6.5.0 不应命中（规则表未收录）")
	}
}

func TestGuessOSAndContainer(t *testing.T) {
	cases := map[string]string{
		"Linux host 5.15.0-91-generic #101-Ubuntu":    "ubuntu",
		"Linux host 4.19.0-6-amd64 #1 SMP Debian":     "debian",
		"Linux host 5.14.0-70.el9.x86_64":             "linux",
		"Microsoft Windows [Version 10.0.19045.3803]": "windows",
		"": "unknown",
	}
	for in, want := range cases {
		if got := guessOS(in, ""); got != want {
			t.Fatalf("guessOS(%q) = %q，期望 %q", in, got, want)
		}
	}
	if got := guessOS("", "NAME=\"Alpine Linux\""); got != "alpine" {
		t.Fatalf("os-release 里 alpine 应识别，实际 %q", got)
	}
	if !detectContainer("overlay on / type overlay", "", "") {
		t.Fatal("overlay 根应判为容器")
	}
	if detectContainer("/dev/sda1 on / type ext4", "PATH=/usr/bin", "") {
		t.Fatal("普通物理机不应判为容器")
	}
}

func TestSudoAllAndWritableCron(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{
		IDOutput: "uid=1001(www) gid=1001(www)",
		SudoList: "User www may run the following commands on host:\n" +
			"    (root) ALL\n" +
			"    (ALL : ALL) ALL\n",
		Cron: "/etc/crontab: * * * * * root /opt/backup.sh\n/opt/backup.sh 权限 -rwxrwxrwx root root\n",
	})
	var sudo, cron bool
	for _, p := range rep.Paths {
		switch p.ID {
		case "sudo_nopasswd":
			sudo = true
		case "cron_writable":
			cron = true
		}
	}
	if !sudo {
		t.Fatalf("(root) ALL 应识别为 sudo 提权路径，实际 %+v", rep.Paths)
	}
	if !cron {
		t.Fatalf("含 root cron 应产出 cron_writable 路径，实际 %+v", rep.Paths)
	}
}

func TestContainerHostMount(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{
		IDOutput: "uid=1001(www)",
		Mounts:   "overlay on / type overlay (rw,relatime)\n/dev/sdb1 on /host rw,relatime\n",
	})
	var mount bool
	for _, p := range rep.Paths {
		if p.ID == "container_host_mount" {
			mount = true
		}
	}
	if !mount {
		t.Fatalf("容器内挂载可写宿主目录应命中，实际 %+v", rep.Paths)
	}
	if !rep.InContainer {
		t.Fatal("overlay 根应判定为容器内")
	}
}

func TestSharedHostingBypassNote(t *testing.T) {
	rep := AnalyzePrivilege(PrivInput{IDOutput: "uid=1001(www)", TargetKind: "shared_hosting"})
	if len(rep.BypassNotes) < 2 {
		t.Fatalf("共享托管应给两条专用提示，实际 %+v", rep.BypassNotes)
	}
}

func TestSudoBinaryExtraction(t *testing.T) {
	cases := map[string]string{
		"(root) NOPASSWD: /usr/bin/vim": "/usr/bin/vim",
		"(ALL : ALL) /usr/bin/find":     "/usr/bin/find",
		"(root) /usr/bin/python3 *":     "/usr/bin/python3",
		"(root) NOPASSWD: ALL":          "",
	}
	for in, want := range cases {
		if got := sudoBinary(in); got != want {
			t.Fatalf("sudoBinary(%q) = %q，期望 %q", in, got, want)
		}
	}
}
