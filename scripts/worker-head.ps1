param([string]$Id)
$f = "d:\pojun\data\transcripts\exp1-worker-i$Id.jsonl"
if (-not (Test-Path $f)) { "missing $f"; exit 0 }
$lines = Get-Content $f -Encoding UTF8 -TotalCount 5
foreach ($l in $lines) {
    if (-not $l) { continue }
    try { $o = $l | ConvertFrom-Json } catch { continue }
    if ($o.message.role -eq 'user') {
        foreach ($c in $o.message.content) {
            if ($c.type -eq 'text') {
                $t = $c.text.TrimStart()
                $n = [Math]::Min(260, $t.Length)
                Write-Output ("head: " + $t.Substring(0, $n))
                exit 0
            }
        }
    }
}
