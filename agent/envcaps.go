package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// envCapNote 是「本进程能干什么特权网络操作」的代码侧说明，追加到 Bash 工具的
// description 上（因此只有真正持有 Bash 的 agent 才会看到它）。放在这里而不是提示词里，
// 是因为它取决于运行形态：Docker 镜像里是 root，systemd 二进制部署下是非 root + 能力位，
// Windows 原生部署下 shell 是 Git Bash——三种情况下模型该敲的命令不一样。判断全部来自
// 运行时事实（euid + CapEff + LookPath），不依赖配置。
//
// 之所以值得单独说一句：agent 在旧版沙箱里为了搞清「masscan 为什么报 PF_PACKET not
// supported」「nmap -sS 为什么说需要 root」烧掉了十几轮，最后退回自写 Python 扫描器。
// 这类环境事实一次讲清楚，比让模型反复试探便宜得多。
var (
	envCapOnce sync.Once
	envCapText string
)

// WordlistDirs is the ordered list of directories searched for wordlists, set by
// the server at startup: <data>/wordlists first (operator-installed, may hold the
// big SecLists files), then the repo-shipped wordlists/ (survives a fresh clone —
// anything under data/ is gitignored and disappears on redeploy).
var WordlistDirs []string

// EnvCapabilityNote returns the code-owned environment capability block. Linux
// gets the /proc + capability description; Windows gets the shell/toolset
// description (Git Bash vs PowerShell, which CLIs exist, which paths work);
// other platforms get nothing.
//
// The wordlist block is appended outside the cache: a wordlist directory is a
// runtime resource an operator may add or remove without restarting, so it is
// re-probed on each assembly (a handful of os.Stat calls, negligible).
func EnvCapabilityNote() string {
	envCapOnce.Do(func() { envCapText = buildEnvCapNote() })
	return envCapText + wordlistNote()
}

// wordlistNote names the wordlists, or states plainly that none are installed.
//
// The "none" branch matters as much as the "here they are" branch. A silently
// empty block is indistinguishable from "not mentioned", so the worker goes back
// to probing `ls ~/seclists` / `ls /c/seclists` round after round and the planner
// reads those misses as the direction being hard. Saying "there is no dictionary,
// use nuclei templates / passive sources instead" costs one line and ends it.
func wordlistNote() string {
	entries := []struct{ file, use string }{
		{"common.txt", "目录/文件枚举（4.7k）"},
		{"raft-small-words.txt", "目录/文件枚举，更大更全（43k）"},
		{"subdomains-5000.txt", "子域/虚拟主机枚举（5k）"},
		{"params.txt", "参数名枚举（6.4k）"},
	}
	found := make(map[string]string, len(entries))
	for _, e := range entries {
		for _, d := range WordlistDirs {
			if d == "" {
				continue
			}
			p := filepath.Join(d, e.file)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				found[e.file] = p
				break
			}
		}
	}
	if len(found) == 0 {
		return "\n- **本机没有装目录/子域字典**。不要去找 seclists——不存在，试多少轮都不会有。" +
			"目录枚举改用 `nuclei -t http/exposures/ -t http/misconfiguration/`（模板自带路径，不需要词表）；" +
			"子域用 `subfinder -d <domain> -all` + `dnsx`（被动源，不需要词表）；" +
			"确实需要 `ffuf -w` 时，从已抓到的 JS/HTML 里 `grep -oE '/[a-z0-9_/-]+'` 提取路径当词表。\n"
	}
	var b strings.Builder
	b.WriteString("\n- **字典已就位**（不必再找 seclists），`ffuf`/`gobuster`/`feroxbuster` 的 `-w` 直接给绝对路径：\n")
	for _, e := range entries {
		if p, ok := found[e.file]; ok {
			b.WriteString("  · `" + p + "` —— " + e.use + "\n")
		}
	}
	return b.String()
}

// capBit reports whether the effective capability set includes the given CAP_* bit
// number (CAP_NET_RAW=13, CAP_NET_ADMIN=12, CAP_NET_BIND_SERVICE=10 on Linux).
func capBit(caps uint64, bit uint) bool { return caps&(1<<bit) != 0 }

// effectiveCaps parses CapEff out of /proc/self/status (hex, no 0x prefix).
// Returns 0 when unavailable — callers then just describe the degraded case.
func effectiveCaps() uint64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "CapEff:")), 16, 64)
		if err != nil {
			return 0
		}
		return v
	}
	return 0
}

func buildEnvCapNote() string {
	if runtime.GOOS == "windows" {
		return windowsShellNote()
	}
	if runtime.GOOS != "linux" {
		return ""
	}
	caps := effectiveCaps()
	root := os.Geteuid() == 0
	raw := root || capBit(caps, 13)   // CAP_NET_RAW
	admin := root || capBit(caps, 12) // CAP_NET_ADMIN
	// 本机面向目标的能力说明。措辞按「先给结论、再给替代方案」写——模型读到的是
	// 当前这台机器的事实，不是建议。
	var b strings.Builder
	b.WriteString("\n\n**本机网络能力**（运行环境事实，直接照此选命令，不要反复试探）：\n")
	switch {
	case root:
		b.WriteString("- 当前进程以 **root** 运行：`nmap -sS/-sU/-O/-PR`、`masscan`、`ping` 等特权扫描可直接用，无需 `--privileged`、无需 sudo。\n")
	case raw && admin:
		b.WriteString("- 当前进程**不是 root**（uid=" + strconv.Itoa(os.Geteuid()) + "），但已授予 CAP_NET_RAW + CAP_NET_ADMIN：raw socket 可用，`masscan`、`ping`、`hping3` 等直接能跑。\n")
		b.WriteString("- **`nmap` 例外**：它按 euid 而不是能力位判断权限，所以 `-sS`/`-sU`/`-O`/`-PR` 这类特权扫描必须**显式加 `--privileged`**（如 `nmap --privileged -sS -Pn -n -p- <target>`）。**不要用 sudo**（没有交互密码，必然卡住）。\n")
	case raw:
		b.WriteString("- 当前进程不是 root，仅授予 CAP_NET_RAW：`masscan`/`ping` 可用；`nmap` 的特权扫描需显式 `--privileged`（它按 euid 判断），且需要 CAP_NET_ADMIN 才能正常发原始包，失败就用 `-sT`。\n")
	default:
		b.WriteString("- 当前进程**无 CAP_NET_RAW**：`masscan`、`nmap -sS`、`nmap -sU`、ARP/`-PR` 扫描**不可用**（会报 PF_PACKET not supported 或 requires root privileges）。\n")
		b.WriteString("- 替代方案：`nmap -sT`（TCP connect 扫描，非特权、结果同样准确，只是慢）、`nmap -sT -sV` 做服务识别。**不要**为了绕过去现写扫描器或尝试 sudo。\n")
	}
	b.WriteString("- `nuclei`、`sqlmap`、`httpx`、`curl` 等不需要特权，直接可用。\n")
	return b.String()
}

// windowsShellNote describes the real command-execution environment on a native
// Windows host. It is appended to the Bash tool description, so only agents that
// can actually run commands ever see it.
//
// Why this exists: with no environment statement, models fall back to whatever
// their training data says about "Windows" — writing PowerShell in one turn and a
// WSL /mnt/d path in the next, then reading the resulting parse error as "the
// method failed" and reporting it upward. The planner cannot tell a refuted
// hypothesis from a quoting mistake, so a wrong shell assumption silently becomes
// a wrong conclusion in the graph. Stating the facts once is far cheaper.
func windowsShellNote() string {
	var b strings.Builder
	b.WriteString("\n\n**本机 Shell 环境**（运行时事实，直接照此写命令，不要试探）：\n")
	if p := gitBashPath(); p != "" {
		b.WriteString("- `Bash` 工具执行的是 **Git for Windows 的 bash**（`" + p + "`）——不是 PowerShell，不是 cmd，也不是 WSL。")
		b.WriteString("`&&`、`;`、`|`、`$(...)`、heredoc、`for`/`if` 全部有效，直接写 POSIX 语法。\n")
	} else {
		b.WriteString("- 本机没有可用 bash，`Bash` 工具回落到 **PowerShell 5.1**：不支持 `&&`（改用 `;`），POSIX 工具不可用。\n")
	}
	b.WriteString("- 路径三种写法都可用：`D:\\pojun\\data`、`D:/pojun/data`、`/d/pojun/data`。")
	b.WriteString("**含反斜杠的路径必须加引号**（`cd \"D:\\pojun\"`），否则 bash 会把 `\\p` 当转义吃掉。")
	b.WriteString("**不要写 `/mnt/d/...`**——那是 WSL 路径，本机不存在。\n")
	b.WriteString("- **不要用 `bash -lc \"...\"` 再包一层**：Bash 工具本身已经是 bash，多套一层会丢掉工作目录并重复加载 profile。命令直接写。\n")
	have, missing := probeCLITools()
	if len(have) > 0 {
		b.WriteString("- 已在 PATH 中，可直接调用：" + strings.Join(have, " ") + "\n")
	}
	if len(missing) > 0 {
		b.WriteString("- 本机**没有**：" + strings.Join(missing, " ") + "。缺 `jq` 用 `python -c` 解析 JSON；缺 `sqlmap`/`dig` 用 `httpx`/`nuclei`/`nslookup` 覆盖同一目标。\n")
	}
	return b.String()
}

// cliToolsToProbe is the shortlist worth naming in the prompt: the tools a web
// and network assessment reaches for first. Naming what exists — and what does
// not — stops the model from spending a round on `command not found`.
var cliToolsToProbe = []string{
	"curl", "wget", "python", "python3", "go", "git", "nmap", "nuclei", "httpx",
	"ffuf", "subfinder", "gobuster", "naabu", "katana", "dalfox", "amass", "dnsx",
	"gau", "waybackurls", "tlsx", "afrog", "kerbrute", "chisel", "interactsh-client",
	"gitleaks", "nikto", "hashcat", "sqlmap", "jq", "dig", "nslookup", "openssl",
}

// probeCLITools splits the shortlist into present/absent by asking the very
// shell the model will use. Go's LookPath is not a substitute: on Windows it
// resolves PATHEXT differently than bash does, so it reports present for paths
// bash answers "command not found" on (sqlmap/dig here), and misses
// extension-less shims it also needs. A wrong "available" claim is worse than
// silence — the model spends a round on a command that cannot run and reads the
// failure as the method being refuted.
func probeCLITools() (have, missing []string) {
	if bash := gitBashPath(); bash != "" {
		script := "for t in " + strings.Join(cliToolsToProbe, " ") +
			"; do command -v $t >/dev/null 2>&1 && echo +$t || echo -$t; done"
		if out, err := exec.Command(bash, "-c", script).Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				switch {
				case strings.HasPrefix(line, "+"):
					have = append(have, line[1:])
				case strings.HasPrefix(line, "-"):
					missing = append(missing, line[1:])
				}
			}
			if len(have)+len(missing) == len(cliToolsToProbe) {
				return have, missing
			}
			have, missing = nil, nil // partial answer: fall through
		}
	}
	home, _ := os.UserHomeDir()
	for _, name := range cliToolsToProbe {
		if _, err := exec.LookPath(name); err == nil {
			have = append(have, name)
			continue
		}
		if home != "" {
			p := filepath.Join(home, "go", "bin", name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				have = append(have, name)
				continue
			}
		}
		missing = append(missing, name)
	}
	return have, missing
}

// gitBashPath mirrors resolveBash's preference order: the System32 bash.exe is
// the WSL launcher and cannot see C:/ local paths, so Git for Windows wins
// whenever it is installed.
func gitBashPath() string {
	for _, p := range []string{
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\bash.exe`,
		`C:\Program Files (x86)\Git\bin\bash.exe`,
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return ""
}
