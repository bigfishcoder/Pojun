$ErrorActionPreference = 'Stop'
$dir = 'd:\pojun\data\wordlists'
if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Path $dir | Out-Null }

$base = 'https://raw.githubusercontent.com/danielmiessler/SecLists/master'
$files = @(
    @{ url = "$base/Discovery/Web-Content/common.txt";                              name = 'common.txt' },
    @{ url = "$base/Discovery/Web-Content/raft-small-words.txt";                     name = 'raft-small-words.txt' },
    @{ url = "$base/Discovery/DNS/subdomains-top1million-5000.txt";                 name = 'subdomains-5000.txt' },
    @{ url = "$base/Discovery/Web-Content/burp-parameter-names.txt";                 name = 'params.txt' }
)

foreach ($f in $files) {
    $out = Join-Path $dir $f.name
    try {
        Invoke-WebRequest -UseBasicParsing -Uri $f.url -OutFile $out -TimeoutSec 60
        $n = (Get-Content $out | Measure-Object -Line).Lines
        Write-Output ("OK   {0,-26} {1,7} lines  {2,7} KB" -f $f.name, $n, [int]((Get-Item $out).Length / 1KB))
    } catch {
        Write-Output ("FAIL {0}: {1}" -f $f.name, $_.Exception.Message)
    }
}
