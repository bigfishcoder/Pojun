# planner-peek: dump the planner's last N assistant turns (thinking + text + tools).
# The planner transcript records only messages, never the system prompt or tool
# schemas, so this is the only window into how the planner actually reasons.
param(
    [string]$Path = 'd:\pojun\data\transcripts\exp1-planner.jsonl',
    [int]$Tail = 60,
    [int]$Show = 3,
    [int]$ThinkChars = 700,
    [int]$TextChars = 400
)
$lines = Get-Content $Path -Tail $Tail -Encoding UTF8
$rows = @()
foreach ($l in $lines) {
    if (-not $l) { continue }
    try { $o = $l | ConvertFrom-Json } catch { continue }
    if ($o.message.role -ne 'assistant') { continue }
    $think = ''
    $text = ''
    $tools = @()
    foreach ($c in $o.message.content) {
        switch ($c.type) {
            'thinking' { $think += $c.thinking }
            'text' { $text += $c.text }
            'tool_use' { $tools += $c.name }
        }
    }
    $rows += [pscustomobject]@{ ts = $o.timestamp; think = $think; text = $text; tools = ($tools -join ',') }
}
$rows | Select-Object -Last $Show | ForEach-Object {
    Write-Output "=== $($_.ts) ==="
    if ($_.tools) { Write-Output "TOOLS: $($_.tools)" }
    if ($_.think) {
        $t = $_.think
        if ($t.Length -gt $ThinkChars) { $t = $t.Substring(0, $ThinkChars) + ' ...[cut]' }
        Write-Output "THINK: $t"
    } else {
        Write-Output "THINK: (empty)"
    }
    if ($_.text) {
        $x = $_.text
        if ($x.Length -gt $TextChars) { $x = $x.Substring(0, $TextChars) + ' ...[cut]' }
        Write-Output "TEXT: $x"
    }
    Write-Output ''
}
