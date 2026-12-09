$ErrorActionPreference = 'Stop'
$f = 'C:\Users\bigfi\go\pkg\mod\github.com\chu0119\!norma@v0.4.5\tool\task.go'
$bak = $f + '.orig'
$item = Get-Item $f
if ($item.IsReadOnly) { $item.IsReadOnly = $false }
if (-not (Test-Path $bak)) { Copy-Item $f $bak -Force }

$text = [System.IO.File]::ReadAllText($f)
$crlf = $text -match "`r`n"

$old = @'
func shellCmd() (string, []string) {
	if runtime.GOOS == "windows" {
		return "powershell", []string{"-NoProfile", "-NonInteractive", "-Command"}
	}
	return "bash", []string{"-c"}
}
'@
$new = @'
func shellCmd() (string, []string) {
	if runtime.GOOS == "windows" {
		// Prefer a real bash on Windows: the tool prompt tells models to chain
		// steps with && / ; and to reach for POSIX tools (grep/sed/awk/jq/curl),
		// none of which PowerShell 5.1 parses. Fall back to PowerShell only when
		// no bash exists on the host.
		for _, p := range []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files\Git\usr\bin\bash.exe`,
		} {
			if _, err := os.Stat(p); err == nil {
				return p, []string{"-c"}
			}
		}
		if p, err := exec.LookPath("bash"); err == nil {
			return p, []string{"-c"}
		}
		return "powershell", []string{"-NoProfile", "-NonInteractive", "-Command"}
	}
	return "bash", []string{"-c"}
}
'@

if ($crlf) {
    $old = $old -replace "`n", "`r`n"
    $new = $new -replace "`n", "`r`n"
}
if (-not $text.Contains($old)) {
    Write-Output 'PATTERN_NOT_FOUND'
    exit 1
}
[System.IO.File]::WriteAllText($f, $text.Replace($old, $new))
Write-Output 'PATCHED'
