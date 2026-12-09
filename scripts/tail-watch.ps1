# tail-watch: sample the backend log every N seconds and print only new lines.
# Runs entirely inside one process, so repeated polling doesn't burn tool calls.
# -OutFile writes UTF-8 directly (Windows PowerShell 5.1 redirects stdout as ANSI
# and mangles Chinese log lines).
param(
    [string]$Log = 'd:\pojun\data\backend.err.log',
    [int]$Rounds = 6,
    [int]$IntervalSec = 10,
    [int]$LinesPerRound = 5,
    [string]$OutFile = ''
)
function Emit([string]$s) {
    if ($OutFile) { Add-Content -LiteralPath $OutFile -Value $s -Encoding UTF8 }
    else { Write-Output $s }
}
if ($OutFile) { Set-Content -LiteralPath $OutFile -Value '' -Encoding UTF8 }
$seen = (Get-Content $Log -Encoding UTF8 -ErrorAction SilentlyContinue).Count
Emit ("start: existing lines = {0}" -f $seen)
for ($i = 1; $i -le $Rounds; $i++) {
    Start-Sleep -Seconds $IntervalSec
    $all = @(Get-Content $Log -Encoding UTF8 -ErrorAction SilentlyContinue)
    $total = $all.Count
    if ($total -lt $seen) { $seen = 0 }   # log rotated
    if ($total -eq $seen) {
        Emit ("--- round {0} {1}: no new lines ---" -f $i, (Get-Date -Format 'HH:mm:ss'))
        continue
    }
    $new = $all[$seen..($total - 1)]
    $seen = $total
    $interesting = @($new | Where-Object { $_ -match 'Bash|error|BLOCKED|planner|add_intent|record_fact|report_finding|prove_goal|kill_work|steer_work' })
    Emit ("--- round {0} {1}: +{2} lines ({3} tool) ---" -f $i, (Get-Date -Format 'HH:mm:ss'), $new.Count, $interesting.Count)
    $interesting | Select-Object -Last $LinesPerRound | ForEach-Object {
        if ($_.Length -gt 132) { $_.Substring(0, 132) } else { $_ }
    } | ForEach-Object { Emit $_ }
}
