param(
    [string]$ExePath = (Join-Path $PSScriptRoot "..\build\bin\cleanslate.exe"),
    [string]$Thumbprint = "",
    [string]$Subject = "CN=Clean Slate Local Dev",
    [string]$TimestampUrl = "http://timestamp.digicert.com"
)

$ErrorActionPreference = "Stop"

$signtool = Get-Command signtool.exe -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source -First 1
if (-not $signtool) {
    $candidates = @(
        "$env:LOCALAPPDATA\Programs\WindowsSDKBuildTools\signtool.exe"
    ) + (Get-ChildItem "C:\Program Files (x86)\Windows Kits\10\bin\*\x64\signtool.exe" -ErrorAction SilentlyContinue | Sort-Object FullName -Descending | Select-Object -ExpandProperty FullName)
    $signtool = $candidates | Where-Object { Test-Path $_ } | Select-Object -First 1
}
if (-not $signtool) {
    throw "signtool.exe not found. Install Windows SDK BuildTools or add signtool.exe to PATH."
}

if (-not (Test-Path $ExePath)) {
    throw "Executable not found: $ExePath"
}

if (-not $Thumbprint) {
    $cert = Get-ChildItem "Cert:\CurrentUser\My" | Where-Object {
        $_.Subject -eq $Subject -and $_.HasPrivateKey -and $_.NotAfter -gt (Get-Date)
    } | Select-Object -First 1
    if (-not $cert) {
        throw "No valid code-signing certificate with subject '$Subject' found in Cert:\CurrentUser\My. Pass -Thumbprint explicitly or create one first."
    }
    $Thumbprint = $cert.Thumbprint
}

& $signtool sign /sha1 $Thumbprint /fd SHA256 /tr $TimestampUrl /td SHA256 /d "Clean Slate" $ExePath
if ($LASTEXITCODE -ne 0) {
    exit $LASTEXITCODE
}

Get-AuthenticodeSignature $ExePath | Select-Object Status, StatusMessage, @{n='Signer';e={$_.SignerCertificate.Subject}}, @{n='Thumbprint';e={$_.SignerCertificate.Thumbprint}}, @{n='TimeStamper';e={$_.TimeStamperCertificate.Subject}} | Format-List
