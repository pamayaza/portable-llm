<#
.SYNOPSIS
  Fails (exit 1) if any file that a commit could publish contains private or
  machine-specific material. Generic checks are built in. Private names are read
  from local/forbidden-patterns.txt (git-ignored, one literal per line, '#' = comment),
  so this script never contains the names it forbids.
.EXAMPLE
  .\scripts\check-public-ready.ps1
#>
$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Push-Location $repo
try {
    # Tracked + untracked-but-not-ignored = exactly what a commit could publish.
    # quotepath=off + UTF-8 console so non-ASCII file names come back verbatim.
    [Console]::OutputEncoding = [Text.Encoding]::UTF8
    $listed = @(git -c core.quotepath=off ls-files --cached --others --exclude-standard) | Where-Object { $_ }
    if ($LASTEXITCODE -ne 0 -or $listed.Count -eq 0) {
        Write-Host "NOT READY - git listing failed (exit $LASTEXITCODE, $($listed.Count) path(s))." -ForegroundColor Red
        exit 1
    }
    $problems = New-Object System.Collections.Generic.List[string]
    $files = New-Object System.Collections.Generic.List[string]
    foreach ($l in $listed) {
        if (Test-Path -LiteralPath $l -PathType Leaf) { $files.Add($l) }
        else { $problems.Add("$l : listed by git but not found on disk") }
    }

    # Files that must never be published: binaries, model weights, anything under local/.
    $binaryExt = @('.png', '.jpg', '.jpeg', '.gif', '.ico', '.woff', '.woff2', '.ttf', '.pdf', '.zip')
    $forbiddenFile = '(?i)(\.exe$|\.dll$|\.pdb$|\.gguf$|^local/)'

    $generic = @(
        @{ Name = 'user profile path'; Regex = '(?i)(\b[A-Z]:[\\/]+Users[\\/]+|/[a-z]/Users/)' },
        # Not run yet with PowerShell. alice, me, user and x are the neutral
        # names used by the tests and the documentation.
        @{ Name = 'home folder path';  Regex = '(?<![\w.])/home/(?!(?:alice|me|user|x)(?![\w-]))[A-Za-z_][\w-]*' },
        @{ Name = 'e-mail address';    Regex = '[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}' },
        @{ Name = 'private key';       Regex = '-----BEGIN [A-Z ]*PRIVATE KEY-----' },
        @{ Name = 'Hugging Face token'; Regex = '\bhf_[A-Za-z0-9]{20,}' },
        @{ Name = 'secret assignment'; Regex = '(?i)\b(password|passwd|secret|api[_-]?key)\s*[:=]\s*["'']?[^\s"'']{6,}' }
    )

    $private = @()
    $patternsFile = Join-Path $repo 'local\forbidden-patterns.txt'
    if (Test-Path $patternsFile) {
        $private = Get-Content $patternsFile -Encoding UTF8 |
            ForEach-Object { $_.Trim() } |
            Where-Object { $_ -and -not $_.StartsWith('#') }
    } else {
        Write-Host "WARNING: local\forbidden-patterns.txt not found; running generic checks only." -ForegroundColor Yellow
    }

    foreach ($f in $files) {
        if ($f -match $forbiddenFile) { $problems.Add("$f : forbidden file type or location"); continue }
        $len = (Get-Item -LiteralPath $f).Length
        if ($len -gt 5MB) { $problems.Add("$f : larger than 5 MB ($len bytes)"); continue }
        if ($binaryExt -contains [IO.Path]::GetExtension($f).ToLowerInvariant()) { continue }

        foreach ($g in $generic) {
            foreach ($m in (Select-String -LiteralPath $f -Pattern $g.Regex -Encoding UTF8 -AllMatches)) {
                $problems.Add("$f`:$($m.LineNumber) : $($g.Name)")
            }
        }
        foreach ($p in $private) {
            foreach ($m in (Select-String -LiteralPath $f -Pattern ([regex]::Escape($p)) -Encoding UTF8 -AllMatches)) {
                $problems.Add("$f`:$($m.LineNumber) : private pattern")
            }
        }
    }

    if ($problems.Count -gt 0) {
        Write-Host "NOT READY - $($problems.Count) problem(s):" -ForegroundColor Red
        $problems | ForEach-Object { Write-Host "  $_" }
        exit 1
    }
    Write-Host "READY - $($files.Count) file(s) checked, no problems." -ForegroundColor Green
    exit 0
}
finally { Pop-Location }
