[CmdletBinding()]
param(
    [string]$OutputPath = 'dist/gormlin.exe',

    # Build with a frontend\node_modules linked from outside this checkout (a
    # shared module cache): npm ci is skipped and the linked modules are used
    # as they are. Without it the build refuses such a link (npm ci would
    # delete the target's contents). A frontend directory linked outside the
    # checkout is refused even with this switch.
    [switch]$LinkedNodeModules
)

$ErrorActionPreference = 'Stop'
$stopwatch = [System.Diagnostics.Stopwatch]::StartNew()

function Invoke-NativeStep {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)]
        [string]$Step,

        [Parameter(Mandatory)]
        [string]$FilePath,

        [string[]]$Arguments = @(),

        [switch]$CaptureOutput
    )

    Write-Host "==> $Step"
    # Tool output and errors pass through PowerShell as text, so the build log
    # and a redirected run hold every line; a captured step's value is its
    # stdout alone. Failure is the exit code below; Continue keeps Windows
    # PowerShell from stopping on the first line a tool writes to stderr.
    $ErrorActionPreference = 'Continue'
    try {
        if ($CaptureOutput) {
            $output = & $FilePath @Arguments 2>&1 | ForEach-Object {
                if ($_ -is [System.Management.Automation.ErrorRecord]) { Write-Host "$_" } else { $_ }
            }
        }
        else {
            & $FilePath @Arguments 2>&1 | ForEach-Object { "$_" }
        }
    }
    catch {
        throw "$Step failed to start: $($_.Exception.Message)"
    }

    $exitCode = $LASTEXITCODE
    if ($exitCode -ne 0) {
        throw "$Step failed with exit code $exitCode"
    }

    if ($CaptureOutput) {
        return ((@($output) -join [Environment]::NewLine).Trim())
    }
}

function Invoke-InDirectory {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)]
        [string]$Path,

        [Parameter(Mandatory)]
        [scriptblock]$Action
    )

    Push-Location -LiteralPath $Path
    try {
        & $Action
    }
    finally {
        Pop-Location
    }
}

$exitCode = 0
$buildLog = $null
$consoleEncoding = $null
try {
    $repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
    $exePath = if ([System.IO.Path]::IsPathRooted($OutputPath)) {
        [System.IO.Path]::GetFullPath($OutputPath)
    } else {
        [System.IO.Path]::GetFullPath((Join-Path $repoRoot $OutputPath))
    }
    $outputDirectory = Split-Path -Parent $exePath
    if ([string]::IsNullOrWhiteSpace($outputDirectory)) {
        throw "STEP output: executable output has no parent directory: $exePath"
    }
    if (-not (Test-Path -LiteralPath $outputDirectory -PathType Container)) {
        New-Item -ItemType Directory -Path $outputDirectory -Force | Out-Null
    }
    # Every build keeps its complete log beside the executable it makes: the
    # step lines, each tool's output and errors, and the result. The next
    # build to the same place replaces it.
    $transcriptPath = Join-Path $outputDirectory 'build.log'
    Start-Transcript -LiteralPath $transcriptPath -Force | Out-Null
    $buildLog = $transcriptPath
    Write-Host "REPO ROOT: $repoRoot"
    Write-Host "BUILD LOG: $buildLog"
    # Tools write UTF-8 into the pipe that carries their output here, so the
    # build reads and writes UTF-8 until it ends.
    try {
        $previousEncoding = [Console]::OutputEncoding
        [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
        $consoleEncoding = $previousEncoding
    }
    catch {
        Write-Host "note: tool output is read in the console's own code page: $($_.Exception.Message)"
    }

    Push-Location -LiteralPath $repoRoot
    try {
        $frontendDir = Join-Path $repoRoot 'frontend'
        $frontendDist = Join-Path $frontendDir 'dist'
        $packageLock = Join-Path $frontendDir 'package-lock.json'
        $assetDist = Join-Path $repoRoot 'internal/assets/dist'

        if (-not (Test-Path -LiteralPath $frontendDir -PathType Container)) {
            throw "STEP frontend: directory is missing: $frontendDir"
        }
        if (-not (Test-Path -LiteralPath $packageLock -PathType Leaf)) {
            throw "STEP frontend dependency check: package-lock.json is missing: $packageLock"
        }
        . (Join-Path $PSScriptRoot 'build-nodemodules.ps1')
        $modulesLink = Get-ExternalFrontendModulesLink -RepoRoot $repoRoot
        if ($modulesLink -and $modulesLink.Frontend) {
            # -LinkedNodeModules does not cover this: npm run build would also
            # write generated wire types and dist into the other place.
            Write-Host ("ERROR build.frontend.node_modules_guard: refusing the frontend build link={0} link_type={1} target={2} real_target={3} checkout={4} reason=`"{5}`" cause=`"npm ci and npm run build would delete and write files outside this checkout through the frontend link`" fix=`"remove the link (rmdir removes only the link) and build from a checkout whose frontend is its own directory`"" -f $modulesLink.Link, $modulesLink.LinkType, $modulesLink.Target, $modulesLink.RealTarget, $modulesLink.Checkout, $modulesLink.Reason)
            throw "STEP frontend node_modules guard: $($modulesLink.Link) is linked outside this checkout or cannot be resolved ($($modulesLink.RealTarget)); npm ci was not run"
        }
        if ($modulesLink -and -not $LinkedNodeModules) {
            Write-Host ("ERROR build.frontend.node_modules_guard: refusing npm ci link={0} link_type={1} target={2} real_target={3} checkout={4} reason=`"{5}`" cause=`"npm ci deletes the contents of node_modules through a junction or symbolic link, so it would delete files outside this checkout`" fix=`"remove the link (rmdir removes only the link) or pass -LinkedNodeModules to build with the linked modules and skip npm ci`"" -f $modulesLink.Link, $modulesLink.LinkType, $modulesLink.Target, $modulesLink.RealTarget, $modulesLink.Checkout, $modulesLink.Reason)
            throw "STEP frontend node_modules guard: $($modulesLink.Link) is linked outside this checkout or cannot be resolved ($($modulesLink.RealTarget)); npm ci was not run"
        }
        if ($modulesLink) {
            Write-Host ("INFO build.frontend.node_modules_guard: -LinkedNodeModules: skipping npm ci, building with the linked modules as they are link={0} link_type={1} real_target={2} checkout={3} reason=`"{4}`"" -f $modulesLink.Link, $modulesLink.LinkType, $modulesLink.RealTarget, $modulesLink.Checkout, $modulesLink.Reason)
        }
        else {
            Invoke-InDirectory -Path $frontendDir -Action {
                Invoke-NativeStep -Step 'frontend npm ci' -FilePath 'npm' -Arguments @('ci')
            }
        }
        Invoke-InDirectory -Path $frontendDir -Action {
            Invoke-NativeStep -Step 'frontend npm run build' -FilePath 'npm' -Arguments @('run', 'build')
        }

        try {
            Write-Host '==> copy frontend bundle to internal/assets/dist'
            if (-not (Test-Path -LiteralPath $frontendDist -PathType Container)) {
                throw "build output is missing: $frontendDist"
            }
            if (-not (Test-Path -LiteralPath $assetDist -PathType Container)) {
                New-Item -ItemType Directory -Path $assetDist -Force | Out-Null
            }

            # Only generated assets in this checkout may be removed. Refuse a
            # junction anywhere below internal or in the generated output.
            foreach ($assetAncestor in @('internal', 'internal/assets', 'internal/assets/dist')) {
                $assetDirectory = Get-Item -LiteralPath (Join-Path $repoRoot $assetAncestor) -Force
                if (($assetDirectory.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
                    throw "Generated asset cleanup cannot traverse a linked directory: $($assetDirectory.FullName)"
                }
            }
            if (@(Get-ChildItem -LiteralPath $assetDist -Recurse -Force |
                Where-Object { ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 }).Count -gt 0) {
                throw "Generated asset cleanup found a linked entry inside $assetDist"
            }

            Get-ChildItem -LiteralPath $assetDist -Force |
                Where-Object { $_.Name -ne 'PLACEHOLDER.txt' } |
                ForEach-Object { Remove-Item -LiteralPath $_.FullName -Recurse -Force }
            Get-ChildItem -LiteralPath $frontendDist -Force |
                Where-Object { $_.Name -ne 'PLACEHOLDER.txt' } |
                ForEach-Object { Copy-Item -LiteralPath $_.FullName -Destination $assetDist -Recurse -Force }
        }
        catch {
            throw "STEP frontend bundle copy failed: $($_.Exception.Message)"
        }

        $gitDescribe = Invoke-NativeStep -Step 'build version (tools/buildversion)' -FilePath 'go' `
            -Arguments @('run', './tools/buildversion') -CaptureOutput
        $gitCommit = Invoke-NativeStep -Step 'git rev-parse --short=12 HEAD' -FilePath 'git' `
            -Arguments @('rev-parse', '--short=12', 'HEAD') -CaptureOutput
        $cefPin = Get-Content -LiteralPath (Join-Path $PSScriptRoot 'cef\pin.json') -Raw | ConvertFrom-Json
        $cefBuild = $cefPin.platforms.'windows-x64'.artifact
        $buildTime = [DateTimeOffset]::UtcNow.ToString(
            "yyyy-MM-dd'T'HH:mm:ss'Z'",
            [Globalization.CultureInfo]::InvariantCulture
        )
        # The SDK's GUI bootstrap owns the executable subsystem and CEF
        # sandbox. Go is loaded from the companion c-shared DLL.
        $ldflags = "-s -w -X github.com/jeffpierce/gormlin/internal/assets.BuildVersion=$gitDescribe -X github.com/jeffpierce/gormlin/internal/assets.BuildTime=$buildTime -X github.com/jeffpierce/gormlin/internal/assets.BuildCommit=$gitCommit -X github.com/jeffpierce/gormlin/internal/assets.CEFBuild=$cefBuild"

        # CGO_ENABLED must be 1: the browser host embeds CEF (cef_binary, C
        # API) via cgo bindings, so a pure-Go toolchain cannot link it. See
        # tools/build-cgo.ps1 for CC/CEF resolution.
        . (Join-Path $PSScriptRoot 'build-cgo.ps1')
        $cgo = Resolve-CgoBuildInputs -RepoRoot $repoRoot -ToolsDir $PSScriptRoot -OutputPath $exePath

        $oldCgoEnabled = $env:CGO_ENABLED
        $oldCc = $env:CC
        $oldCgoCflags = $env:CGO_CFLAGS
        if ([IO.Path]::GetExtension($exePath) -ine '.exe') { throw 'OutputPath must name a Windows .exe' }
        $dllPath = [IO.Path]::ChangeExtension($exePath, '.dll')
        $work = Join-Path $outputDirectory ('.gormlin-windows-build-' + [guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Path $work | Out-Null
        try {
            $env:CGO_ENABLED = '1'
            $env:CC = $cgo.CcPath
            $env:CGO_CFLAGS = (($cgo.CefCflags + ' ' + $oldCgoCflags).Trim())
            $stageDll = Join-Path $work ([IO.Path]::GetFileName($dllPath))
            $stageCef = Join-Path $work 'cef'
            New-Item -ItemType Directory -Path $stageCef | Out-Null
            $stageHost = Join-Path $stageCef 'gormlin-go.dll'
            $stageExe = Join-Path $work ([IO.Path]::GetFileName($exePath))
            Invoke-NativeStep -Step 'go build (privileged Gormlin host DLL)' -FilePath 'go' -Arguments @(
                'build', '-trimpath', '-tags', 'cefbootstrapdll', '-buildmode=c-shared',
                '-ldflags', "$ldflags -extldflags=-static", '-o', $stageHost, './cmd/gormlin'
            )
            . (Join-Path $PSScriptRoot 'build-windows-bootstrap.ps1')
            $hostHash = (Get-FileHash -LiteralPath $stageHost -Algorithm SHA256).Hash
            $hashBytes = @(for ($j = 0; $j -lt $hostHash.Length; $j += 2) { '0x' + $hostHash.Substring($j, 2) })
            ('static const unsigned char k_gormlin_host_sha256[32] = {' + ($hashBytes -join ',') + '};') |
                Set-Content -LiteralPath (Join-Path $work 'gormlin_host_hash.h') -Encoding ascii
            $shimRoot = Join-Path $repoRoot 'internal/browser/cef'
            $rendererSources = @(
                'shim_read_common.c', 'shim_read_render.c', 'shim_read_render_eval.c',
                'shim_page_canvas_render.c',
                'shim_shell_render.c', 'shim_shell_menu_render.c', 'shim_shell_wire.c',
                'shim_webmcp_common.c', 'shim_webmcp_render.c', 'shim_webmcp_render_msg.c',
                'shim_webmcp_install.c', 'shim_context_menu_render_effect.c', 'shim_context_menu_render_result.c',
                'shim_webrtc_render.c', 'shim_webrtc_shared.c', 'shim_ext_render.c', 'shim_input_observe_render.c', 'shim_page_frames_render.c',
                'shim_navigation_ref.c', 'shim_pin.c', 'shim_refcount.c',
                'shim_process_switches.c', 'shim_callhome_switches.c', 'shim_child_crash_windows.c',
                'shim_os_version_windows.c', 'shim_home_scheme.c'
            ) | ForEach-Object { Join-Path $shimRoot $_ }
            $nativeArgs = @('-shared', '-O2', '-static-libgcc', '-DCEF_API_VERSION=CEF_API_VERSION_LAST',
                '-DGORMLIN_CEF_NATIVE_CHILD', "-I$($cgo.CefSdkRoot)", "-I$shimRoot", "-I$work",
                (Join-Path $PSScriptRoot 'windows/cef-native-client.c')) + @($rendererSources) +
                @('-luser32', '-lshell32', '-lbcrypt', '-ladvapi32', '-o', $stageDll)
            Invoke-NativeStep -Step 'build C-only CEF bootstrap client' -FilePath $cgo.CcPath -Arguments $nativeArgs
            New-WindowsBootstrap -SdkRoot $cgo.CefSdkRoot -Target $stageExe -Work $work -BuildVersion $gitDescribe
            $stageElf = Join-Path $work 'chrome_elf.dll'
            Copy-Item -LiteralPath (Join-Path $cgo.CefSdkRoot 'Release/chrome_elf.dll') -Destination $stageElf
            # Prove exports/manifest/side-by-side layout and redirected CLI
            # dispatch before moving any of the staged files to the output.
            $versionOutput = Invoke-NativeStep -Step 'bootstrapped --version' -FilePath $stageExe -Arguments @('--version') -CaptureOutput
            if ($versionOutput -cne "gormlin version $gitDescribe") { throw "Unexpected bootstrapped --version output: $versionOutput" }
            Move-Item -LiteralPath $stageHost -Destination (Join-Path $outputDirectory 'cef/gormlin-go.dll') -Force
            Move-Item -LiteralPath $stageDll -Destination $dllPath -Force
            Move-Item -LiteralPath $stageElf -Destination (Join-Path $outputDirectory 'chrome_elf.dll') -Force
            Move-Item -LiteralPath $stageExe -Destination $exePath -Force
        }
        finally {
            $env:CGO_ENABLED = $oldCgoEnabled
            $env:CC = $oldCc
            $env:CGO_CFLAGS = $oldCgoCflags
            Remove-Item -LiteralPath $work -Recurse -Force
        }
        Write-Host ("Built {0} -> {1} in {2}s" -f $gitDescribe, $exePath, $stopwatch.Elapsed.TotalSeconds.ToString('F2', [Globalization.CultureInfo]::InvariantCulture))
    }
    finally {
        Pop-Location
    }
}
catch {
    # Continue writes the failure now, so the build log records it before the
    # log is closed; the exit code below still reports the failure.
    $ErrorActionPreference = 'Continue'
    Write-Error "BUILD FAILED: $($_.Exception.Message)"
    $exitCode = 1
}
finally {
    if ($consoleEncoding) {
        [Console]::OutputEncoding = $consoleEncoding
    }
    if ($buildLog) {
        Stop-Transcript | Out-Null
        Write-Host "Build log: $buildLog"
    }
}
exit $exitCode
