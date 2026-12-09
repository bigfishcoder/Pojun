# Dump the most recent tool_result payloads from a transcript, newest last.
param(
    [string]$Path = 'd:\pojun\data\transcripts\exp1-planner.jsonl',
    [int]$Tail = 80,
    [string]$Match = '',
    [int]$Show = 2
)
$lines = Get-Content $Path -Tail $Tail -Encoding UTF8
$results = @()
foreach ($l in $lines) {
    if (-not $l) { continue }
    try { $o = $l | ConvertFrom-Json } catch { continue }
    if ($o.type -ne 'message') { continue }
    foreach ($c in $o.message.content) {
        if ($c.type -ne 'tool_result') { continue }
        $body = ''
        if ($c.content -is [string]) { $body = $c.content }
        elseif ($c.content) { foreach ($b in $c.content) { if ($b.text) { $body += $b.text } } }
        $results += [pscustomobject]@{ ts = $o.timestamp; body = $body }
    }
}
$sel = $results
if ($Match) { $sel = $results | Where-Object { $_.body -match $Match } }
$sel | Select-Object -Last $Show | ForEach-Object {
    Write-Output "=== $($_.ts) ==="
    if ($_.body.Length -gt 1200) { Write-Output ($_.body.Substring(0, 1200) + ' ...[cut]') } else { Write-Output $_.body }
    Write-Output ''
}
