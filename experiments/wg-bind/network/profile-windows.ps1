# Run in elevated PowerShell on a disposable Windows host with Wintun installed.
# This split profile uses only test addresses and leaves the default routes alone.
#Requires -RunAsAdministrator
$ErrorActionPreference = 'Stop'
$tool = Join-Path $env:ProgramFiles 'Engarde\wg-engarde.exe'
$name = "egtest$PID"
$folder = New-Item -ItemType Directory -Path (Join-Path $env:TEMP ([guid]::NewGuid()))
$profile = Join-Path $folder.FullName "$name.conf"
function New-TestKey {
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        $key = New-Object byte[] 32
        $rng.GetBytes($key)
        [Convert]::ToBase64String($key)
    } finally { $rng.Dispose() }
}
function Invoke-Tunnel([string] $operation) {
    & $tool $operation $profile
    if ($LASTEXITCODE -ne 0) { throw "wg-engarde $operation failed ($LASTEXITCODE)" }
}
$up = $false
try {
    @"
[Interface]
PrivateKey = $(New-TestKey)
Address = 198.18.51.1/32, fd13:51::1/128
MTU = 1350
DNS = 198.18.51.2
[Peer]
PublicKey = $(New-TestKey)
AllowedIPs = 198.18.51.2/32, fd13:51::2/128
"@ | Set-Content -Encoding ascii $profile
    Invoke-Tunnel up
    $up = $true
    Invoke-Tunnel status
    foreach ($ip in '198.18.51.1','fd13:51::1') {
        Get-NetIPAddress -InterfaceAlias $name -IPAddress $ip | Out-Null
    }
    foreach ($prefix in '198.18.51.2/32','fd13:51::2/128') {
        Get-NetRoute -InterfaceAlias $name -DestinationPrefix $prefix | Out-Null
    }
    if ((Get-NetIPInterface -InterfaceAlias $name -AddressFamily IPv4).NlMtu -ne 1350) { throw 'Incorrect MTU' }
    if ((Get-DnsClientServerAddress -InterfaceAlias $name -AddressFamily IPv4).ServerAddresses -notcontains '198.18.51.2') { throw 'DNS missing' }
    Invoke-Tunnel down
    $up = $false
    if (Get-NetAdapter -Name $name -ErrorAction SilentlyContinue) { throw 'Adapter still present' }
    if (Get-Service -Name ('Engarde$' + $name) -ErrorAction SilentlyContinue) { throw 'Service still present' }
    'PASS Windows managed split tunnel'
} finally {
    try { if ($up) { Invoke-Tunnel down } }
    finally { Remove-Item -Recurse -Force $folder.FullName }
}
