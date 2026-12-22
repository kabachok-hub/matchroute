[CmdletBinding()]
param(
    [string]$Version = 'v0.7.2',
    [string]$Go = 'go',
    [string]$MakeNSIS = 'makensis',
    [string]$OutputDirectory = 'dist'
)

$ErrorActionPreference = 'Stop'
if ($Version -notmatch '^v\d+\.\d+\.\d+(?:-[a-zA-Z0-9.-]+)?$') {
    throw 'Version must have the form v0.1.0.'
}
$Go = (Get-Command $Go -CommandType Application).Source
$MakeNSIS = (Get-Command $MakeNSIS -CommandType Application).Source
$root = Split-Path -Parent $PSScriptRoot
$env:CGO_ENABLED = '0'
$env:GOTOOLCHAIN = 'local'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'

function Invoke-Go {
    & $Go @args
    if ($LASTEXITCODE -ne 0) {
        throw "Go command failed: $($args[0]), exit $LASTEXITCODE"
    }
}

function Get-VerifiedArchive($Uri, $Path, $Hash) {
    if (-not (Test-Path -LiteralPath $Path)) {
        Invoke-WebRequest -Uri $Uri -OutFile $Path
    }
    if ((Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash -ne $Hash) {
        throw "SHA-256 mismatch: $Path"
    }
}

Push-Location $PSScriptRoot
try {
    $out = New-Item -ItemType Directory -Path $OutputDirectory -Force
    $cache = New-Item -ItemType Directory -Path 'dist/matchroute-build' -Force
    Set-Content -LiteralPath (Join-Path $PSScriptRoot 'dist/go.mod') -Value 'module fnport.invalid/build-artifacts'
    $bundleName = "MatchRoute-$Version-windows-x64"
    $bundle = New-Item -ItemType Directory -Path (Join-Path $out.FullName $bundleName) -Force
    $fakes = New-Item -ItemType Directory -Path (Join-Path $bundle.FullName 'fakes') -Force
    Copy-Item -Path (Join-Path $root 'fnport/files/quic_initial_*.bin') -Destination 'internal/fakes'
    Copy-Item -Path (Join-Path $root 'fnport/files/quic_initial_*.bin') -Destination $fakes.FullName

    $wintun = Join-Path $cache.FullName 'wintun-0.14.1.zip'
    Get-VerifiedArchive 'https://www.wintun.net/builds/wintun-0.14.1.zip' $wintun '07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51'
    Expand-Archive -LiteralPath $wintun -DestinationPath $cache.FullName -Force
    $dll = Join-Path $cache.FullName 'wintun/bin/amd64/wintun.dll'
    if ((Get-FileHash -LiteralPath $dll -Algorithm SHA256).Hash -ne 'e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce') {
        throw 'Unexpected wintun.dll'
    }
    Copy-Item -LiteralPath $dll -Destination $bundle.FullName
    $embedWintun = Join-Path $PSScriptRoot 'fnport/wintun_amd64.dll'
    Copy-Item -LiteralPath $dll -Destination $embedWintun -Force

    $revision = 'c005f35300ce76427dc285481ec5695f5b179cd2'
    $coreArchive = Join-Path $cache.FullName "$revision.tar.gz"
    $coreSource = Join-Path $cache.FullName "sing-box-$revision"
    Get-VerifiedArchive "https://codeload.github.com/SagerNet/sing-box/tar.gz/$revision" $coreArchive '1c4d2b3bf261a8d98e1b026be0bbcddbcb3f53bbca77eb15e8f25f7d4e602e59'
    & tar.exe -xzf $coreArchive -C $cache.FullName
    if ($LASTEXITCODE -ne 0) { throw 'Cannot unpack the sing-box source archive.' }
    $core = Join-Path $bundle.FullName 'sing-box.exe'
    Invoke-Go -C $coreSource build -buildvcs=false -trimpath -tags 'with_quic,with_utls,badlinkname,tfogo_checklinkname0' -ldflags '-s -w -buildid= -checklinkname=0 -X github.com/sagernet/sing-box/constant.Version=1.14.4 -X runtime.godebugDefault=multipathtcp=0,tlssha1=1' -o $core ./cmd/sing-box

    $goroot = Invoke-Go env GOROOT
    $licensePaths = @(
        (Join-Path $root 'LICENSE')
        (Join-Path $goroot 'LICENSE')
        'third_party/wintun-LICENSE.txt'
        'third_party/wgcf-LICENSE.txt'
        'internal/fonts/OFL.txt'
        (Join-Path $root 'fnport/files/quic_initial_vk_com.bin.LICENSE')
        (Join-Path $coreSource 'LICENSE')
        'third_party/sing-box-GPL-3.0.txt'
        'third_party/sing-box-SOURCES.txt'
    )
    Set-Content -LiteralPath 'fnport/licenses.txt' -Value '' -Encoding utf8
    $modules = Invoke-Go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}' ./fnport
    $licenses = foreach ($module in ($modules | Where-Object { $_ } | Sort-Object -Unique)) {
        $name, $modVersion, $dir = $module.Split('|', 3)
        $file = Get-ChildItem -LiteralPath $dir -File | Where-Object Name -Match '^(licen[cs]e|copying|unlicense)' | Select-Object -First 1
        if (-not $file) { throw "Missing license for $name $modVersion" }
        "=== $name $modVersion ==="
        Get-Content -LiteralPath $file.FullName -Raw
    }
    foreach ($path in $licensePaths) {
        $licenses += "=== $(Split-Path -Leaf $path) ==="
        $licenses += Get-Content -LiteralPath $path -Raw
    }
    $licenses | Set-Content -LiteralPath 'fnport/licenses.txt' -Encoding utf8
    Copy-Item -LiteralPath 'fnport/licenses.txt' -Destination (Join-Path $bundle.FullName 'LICENSES.txt')

    Invoke-Go run ./tools/mkicon fnport/winres
    Push-Location fnport
    try {
        Invoke-Go run github.com/tc-hib/go-winres@v0.3.3 make --in winres/winres.json --arch amd64
    } finally {
        Pop-Location
    }
    $env:FNPORT_TEST_SING_BOX = $core
    Invoke-Go vet ./...
    Invoke-Go test -count=1 ./fnport
    $app = Join-Path $bundle.FullName 'MatchRoute.exe'
    $ldflags = "-s -w -H windowsgui -X main.version=$Version -X main.devTrace=off"
    if ($env:MR_RELAY_ADDR -or $env:MR_RELAY_TRUST -or $env:MR_RELAY_TOKEN) {
        if ($env:MR_RELAY_ADDR -notmatch '^[0-9.]+:[0-9]{1,5}$' -or $env:MR_RELAY_TRUST -notmatch '^[A-Za-z0-9+/]{100,}={0,2}$' -or $env:MR_RELAY_TOKEN -notmatch '^[a-f0-9]{64}$') {
            throw 'Invalid MASQUE build settings'
        }
        $ldflags += " -X main.trialEndpoint=$($env:MR_RELAY_ADDR) -X main.relayTrust=$($env:MR_RELAY_TRUST) -X main.relayBootstrap=$($env:MR_RELAY_TOKEN)"
    }
    if ($env:WARP_RELAY_URL) { $ldflags += " -X github.com/YUNGSLXRD/fnport/windows/internal/vpn.warpRelayURL=$($env:WARP_RELAY_URL)" }
    if ($env:WARP_RELAY_HOST) { $ldflags += " -X github.com/YUNGSLXRD/fnport/windows/internal/vpn.warpRelayHost=$($env:WARP_RELAY_HOST)" }
    if ($env:WARP_RELAY_ADDR) { $ldflags += " -X github.com/YUNGSLXRD/fnport/windows/internal/vpn.warpRelayAddr=$($env:WARP_RELAY_ADDR)" }
    if ($env:WARP_RELAY_KEY) { $ldflags += " -X github.com/YUNGSLXRD/fnport/windows/internal/vpn.warpRelayKey=$($env:WARP_RELAY_KEY)" }
    Invoke-Go build -trimpath -tags wintun_embed -ldflags $ldflags -o $app ./fnport
    Remove-Item -LiteralPath $embedWintun -ErrorAction SilentlyContinue

    Add-Type -AssemblyName System.Drawing
    $iconPath = Join-Path $cache.FullName 'matchroute.ico'
    $icon = [System.Drawing.Icon]::ExtractAssociatedIcon($app)
    $iconFile = [System.IO.File]::Create($iconPath)
    try {
        $icon.Save($iconFile)
    } finally {
        $iconFile.Dispose()
        $icon.Dispose()
    }
    $setupName = "$bundleName-setup.exe"
    $setup = Join-Path $out.FullName $setupName
    $numericVersion = $Version.TrimStart('v').Split('-')[0]
    & $MakeNSIS /INPUTCHARSET UTF8 "/DAPP_VERSION=$numericVersion" "/DPAYLOAD=$($bundle.FullName)" "/DAPP_ICON=$iconPath" "/DSETUP_OUTPUT=$setup" 'matchroute.nsi'
    if ($LASTEXITCODE -ne 0) { throw 'NSIS compilation failed.' }
    $digest = Get-FileHash -LiteralPath $setup -Algorithm SHA256
    "$($digest.Hash.ToLowerInvariant())  $setupName" | Set-Content -LiteralPath (Join-Path $out.FullName 'SHA256SUMS.txt') -Encoding ascii
    Get-Item -LiteralPath $setup
} finally {
    if ($embedWintun) { Remove-Item -LiteralPath $embedWintun -ErrorAction SilentlyContinue }
    Pop-Location
}
