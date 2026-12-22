<#
.SYNOPSIS
  Builds llm-pack, llm-run and llm-wizard for every supported system into dist/ and writes
  dist/SHA256SUMS. Windows (amd64) is the tested target; the Windows on ARM, Linux and macOS
  builds are compile-only.
.DESCRIPTION
  Binaries are static (CGO disabled), stripped and built with -trimpath so they
  do not embed local paths. dist/ is git-ignored: nothing built here is ever
  committed.
.EXAMPLE
  .\scripts\build.ps1
#>
$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$dist = Join-Path $repo "dist"

# Tested first, then compile-only targets.
$targets = @(
    @{ GOOS = "windows"; GOARCH = "amd64"; Tested = $true },
    @{ GOOS = "windows"; GOARCH = "arm64"; Tested = $false },
    @{ GOOS = "linux";   GOARCH = "amd64"; Tested = $false },
    @{ GOOS = "linux";   GOARCH = "arm64"; Tested = $false },
    @{ GOOS = "darwin";  GOARCH = "amd64"; Tested = $false },
    @{ GOOS = "darwin";  GOARCH = "arm64"; Tested = $false }
)
# llm-wizard looks for llm-run next to itself and in the sibling dist/<os>-<arch>
# folders, so all programs of one system go in the same folder.
$programs = @("llm-pack", "llm-run", "llm-wizard")

# Start from an empty dist/, but only ever delete the dist/ folder of this repo.
if (Test-Path -LiteralPath $dist) {
    $resolved = (Resolve-Path -LiteralPath $dist).Path
    if ((Split-Path -Leaf $resolved) -ne "dist" -or (Split-Path -Parent $resolved) -ne $repo) {
        Write-Host "Refusing to clean unexpected folder: $resolved" -ForegroundColor Red
        exit 1
    }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}
New-Item -ItemType Directory -Path $dist | Out-Null

$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
$built = New-Object System.Collections.Generic.List[string]
try {
    $env:CGO_ENABLED = "0"
    foreach ($t in $targets) {
        $env:GOOS = $t.GOOS
        $env:GOARCH = $t.GOARCH
        $folder = "$($t.GOOS)-$($t.GOARCH)"
        New-Item -ItemType Directory -Path (Join-Path $dist $folder) | Out-Null
        foreach ($p in $programs) {
            $exe = if ($t.GOOS -eq "windows") { "$p.exe" } else { $p }
            $out = Join-Path (Join-Path $dist $folder) $exe
            & go -C $repo build -trimpath -ldflags "-s -w" -o $out "./src/cmd/$p"
            if ($LASTEXITCODE -ne 0) {
                Write-Host "BUILD FAILED: $p for $folder" -ForegroundColor Red
                exit 1
            }
            $built.Add("$folder/$exe")
        }
        $note = if ($t.Tested) { "tested" } else { "compile-only" }
        Write-Host "built $folder ($note)"
    }
}
finally {
    foreach ($k in $saved.Keys) {
        if ($null -eq $saved[$k]) { Remove-Item "Env:$k" -ErrorAction SilentlyContinue }
        else { Set-Item "Env:$k" $saved[$k] }
    }
}

# SHA256SUMS in the format `sha256sum -c` understands: "<hash>  <path>", LF line endings.
$lines = foreach ($rel in $built) {
    $hash = (Get-FileHash -LiteralPath (Join-Path $dist $rel) -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  $rel"
}
[IO.File]::WriteAllText((Join-Path $dist "SHA256SUMS"), (($lines -join "`n") + "`n"), (New-Object Text.UTF8Encoding($false)))

Write-Host "OK - $($built.Count) binaries and SHA256SUMS written to dist/" -ForegroundColor Green
exit 0
