#Requires -Version 5.1
# Helper for tools/build.ps1: resolves the pinned cgo compiler, ensures CEF is
# fetched beside the exe, for the bootstrap client DLL.
# Split out of build.ps1 to keep that file under the 300-line convention.
#
# Exposes these functions, called via dot-sourcing:
#   . (Join-Path $PSScriptRoot 'build-cgo.ps1')
#   $cgo = Resolve-CgoBuildInputs -RepoRoot $repoRoot -ToolsDir $PSScriptRoot -OutputPath $exe
#     -> @{ CcPath; GccVersionLine; CefDistSize; CefCflags; CefSdkRoot }
$ErrorActionPreference = 'Stop'

function Resolve-CgoBuildInputs {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)]
        [string]$RepoRoot,

        [Parameter(Mandatory)]
        [string]$ToolsDir,
        [Parameter(Mandatory)]
        [string]$OutputPath
    )

    # Resolve a pinned gcc for cgo. CGO_ENABLED must be 1: the browser host
    # embeds CEF (cef_binary, C API) via cgo bindings, so a pure-Go toolchain
    # cannot link it. This is separate from internal/ledger, which
    # deliberately stays on modernc.org/sqlite (pure Go, see
    # internal/ledger/open.go:22) -- other subsystems may take a documented
    # toolchain cost, and the ledger itself is unaffected by cgo being on here.
    $ccPath = $null
    if ($env:GORMLIN_CC) {
        $ccPath = $env:GORMLIN_CC
    }
    else {
        $gccCmd = Get-Command gcc -ErrorAction SilentlyContinue
        if ($gccCmd) {
            $ccPath = $gccCmd.Source
        }
        else {
            $winlibsGcc = Get-ChildItem `
                "$env:LOCALAPPDATA\Microsoft\WinGet\Packages\BrechtSanders.WinLibs.POSIX.UCRT_*\mingw64\bin\gcc.exe" `
                -ErrorAction SilentlyContinue | Select-Object -First 1
            if ($winlibsGcc) {
                $ccPath = $winlibsGcc.FullName
            }
        }
    }
    if (-not $ccPath) {
        throw 'STEP cgo toolchain: no gcc found. Set $env:GORMLIN_CC, put gcc on PATH, or run: winget install BrechtSanders.WinLibs.POSIX.UCRT'
    }
    $gccVersionLine = ((& $ccPath '--version') -join [Environment]::NewLine).Trim().Split([Environment]::NewLine)[0]

    # Keep the compile SDK separate from each staged executable runtime.
    # Place the runtime beside this build's executable, so custom output paths
    # never read from or overwrite the shared dist/cef package.
    $pin = Get-Content -LiteralPath (Join-Path $ToolsDir 'cef\pin.json') -Raw | ConvertFrom-Json
    $platformPin = $pin.platforms.'windows-x64'
    $cefBuild = $platformPin.artifact
    $cefOutputPath = [System.IO.Path]::GetFullPath($OutputPath)
    $outputDirectory = Split-Path -Parent $cefOutputPath
    if ([string]::IsNullOrWhiteSpace($outputDirectory)) {
        throw "STEP cgo runtime staging: executable output has no parent directory: $OutputPath"
    }
    $cefDistDir = Join-Path $outputDirectory 'cef'
    $cefDistLibcef = Join-Path $cefDistDir 'libcef.dll'
    $cefDistPin = Join-Path $cefDistDir '.pin'
    $cefSdkRoot = (& node (Join-Path $ToolsDir 'cef\pin.mjs') sdk-cache-path windows-x64).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($cefSdkRoot)) { throw 'Could not resolve the immutable Windows CEF SDK cache path.' }
    # The fetcher checks/installs the exact SDK pin and validates the target
    # runtime. A valid SDK is reused; a stale/incomplete runtime target fails
    # before any copy, and an absent target is staged beside the executable.
    # Its output and errors go to the host, so the build log records them and
    # they never become part of this function's return value. Failure is the
    # exit code; Continue keeps Windows PowerShell from stopping on the first
    # stderr line.
    & {
        $ErrorActionPreference = 'Continue'
        & powershell -NoProfile -File (Join-Path $ToolsDir 'fetch-cef.ps1') -DistPath $cefDistDir 2>&1
    } | ForEach-Object { Write-Host "$_" }
    if ($LASTEXITCODE -ne 0) { throw "fetch-cef failed with exit code $LASTEXITCODE" }
    if (-not (Test-Path -LiteralPath (Join-Path $cefSdkRoot 'include\cef_api_hash.h') -PathType Leaf) -or
        -not (Test-Path -LiteralPath (Join-Path $cefSdkRoot '.pin') -PathType Leaf) -or
        (Get-Content -LiteralPath (Join-Path $cefSdkRoot '.pin') -Raw).Trim() -ne $cefBuild) {
        throw "fetch-cef did not provide the pinned CEF compile SDK: $cefSdkRoot"
    }
    $apiVersions = Get-Content -LiteralPath (Join-Path $cefSdkRoot 'include\cef_api_versions.h') -Raw
    $apiMatch = [regex]::Match($apiVersions, '(?m)^#define\s+CEF_API_VERSION_LAST\s+CEF_API_VERSION_(\d+)\s*$')
    if (-not $apiMatch.Success -or [int]$apiMatch.Groups[1].Value -ne [int]$pin.apiVersion) {
        throw "CEF SDK API version does not match tools/cef/pin.json (expected $($pin.apiVersion)): $cefSdkRoot"
    }
    if (-not (Test-Path -LiteralPath $cefDistLibcef -PathType Leaf) -or
        -not (Test-Path -LiteralPath $cefDistPin -PathType Leaf) -or
        (Get-Content -LiteralPath $cefDistPin -Raw).Trim() -ne $cefBuild) {
        throw "fetch-cef did not stage the pinned CEF runtime beside the executable: $cefDistDir"
    }
    # CEF 158.0.7 never scrolls to a find match; its copy here is corrected.
    Push-Location (Split-Path -Parent $ToolsDir)
    try {
        & {
            $ErrorActionPreference = 'Continue'
            & go run ./tools/ceffindscroll windows-x64 $cefDistLibcef 2>&1
        } | ForEach-Object { Write-Host "$_" }
        if ($LASTEXITCODE -ne 0) { throw "ceffindscroll failed with exit code $LASTEXITCODE" }
    }
    finally { Pop-Location }

    $cefDistSize = 'unknown'
    if (Test-Path -LiteralPath $cefDistDir -PathType Container) {
        $cefBytes = (Get-ChildItem -LiteralPath $cefDistDir -File -Recurse -Force |
            Measure-Object -Property Length -Sum).Sum
        $cefDistSize = "$cefBytes bytes"
    }

    $cefCacheSalt = (& node (Join-Path $ToolsDir 'cef\pin.mjs') cache-salt windows-x64).Trim()
    if ($LASTEXITCODE -ne 0 -or $cefCacheSalt -notmatch '^GORMLIN_CEF_PIN_[A-F0-9]{64}$') { throw 'Could not resolve the CEF archive-derived CGO cache salt.' }
    # Product C files include paths such as "include/capi/cef_app_capi.h",
    # so the search root is the SDK root (the parent of include/).
    $cefInclude = ([System.IO.Path]::GetFullPath($cefSdkRoot)).Replace('\', '/')
    # Quote the whole field: Go splits CGO_CFLAGS with cmd/internal/quoted,
    # which only honors a quote that starts a field; -I"path" would reach gcc
    # with literal quote characters and the include root would not resolve.
    $cefCflags = ('"-I' + $cefInclude + '" -D' + $cefCacheSalt)
    return @{
        CcPath         = $ccPath
        GccVersionLine = $gccVersionLine
        CefDistSize    = $cefDistSize
        CefCflags      = $cefCflags
        CefSdkRoot     = $cefSdkRoot
    }
}
