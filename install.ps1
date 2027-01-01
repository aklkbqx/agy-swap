param(
  [string]$Version = $env:AGY_SWAP_VERSION,
  [string]$TargetDir = $env:AGY_SWAP_TARGET_DIR,
  [switch]$Insecure = ($env:AGY_SWAP_INSECURE -eq '1')
)

$ErrorActionPreference = 'Stop'
$tlsProto = [Net.SecurityProtocolType]::Tls12
if ([Enum]::IsDefined([Net.SecurityProtocolType], 'Tls13')) {
  $tlsProto = $tlsProto -bor [Net.SecurityProtocolType]::Tls13
}
[Net.ServicePointManager]::SecurityProtocol = $tlsProto

if ([string]::IsNullOrWhiteSpace($Version)) { $Version = '3.3.1' }
if ([string]::IsNullOrWhiteSpace($TargetDir)) { $TargetDir = Join-Path $env:LOCALAPPDATA 'Programs\agy-swap' }

$arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
switch ($arch) {
  'x64' { $arch = 'amd64' }
  'arm64' { $arch = 'arm64' }
  default { throw "Unsupported Windows architecture: $arch" }
}
$tag = if ($Version.StartsWith('v')) { $Version } else { "v$Version" }
$Version = $tag.Substring(1)
if ($Version -notmatch '^\d+\.\d+\.\d+([.-][0-9A-Za-z.-]+)?$') {
  throw "Invalid release version: $Version"
}
$asset = "agy-swap_${tag}_windows_${arch}.exe"
$bases = if ([string]::IsNullOrWhiteSpace($env:AGY_SWAP_RELEASE_MIRROR)) {
  @("https://github.com/aklkbqx/agy-swap/releases/download/$tag")
} else {
  $mirror = $env:AGY_SWAP_RELEASE_MIRROR.Trim().TrimEnd('/')
  if ($mirror -notmatch '^https://') {
    throw "AGY_SWAP_RELEASE_MIRROR must use https://: $mirror"
  }
  if ($mirror.EndsWith("/$tag")) {
    @($mirror)
  } else {
    @("$mirror/$tag", $mirror)
  }
}
$target = Join-Path $TargetDir 'agy-swap.exe'
$tmp = $null
$prevCertCallback = $null
$overrodeCertCallback = $false

try {
  New-Item -ItemType Directory -Force -Path $TargetDir | Out-Null
  $tmp = Join-Path $TargetDir (".agy-swap-install-" + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Force -Path $tmp | Out-Null
  Write-Host "[info] Installing agy-swap $tag for windows/$arch..." -ForegroundColor Cyan
  Write-Host "  Downloading release binary from GitHub..." -ForegroundColor Gray

  $caBundle = $env:AGY_SWAP_CA_BUNDLE
  $useCaBundle = -not $Insecure -and -not [string]::IsNullOrWhiteSpace($caBundle)
  if ($useCaBundle) {
    if (-not (Test-Path -LiteralPath $caBundle -PathType Leaf)) { throw "AGY_SWAP_CA_BUNDLE file was not found: $caBundle" }
    if (-not (Get-Command curl.exe -ErrorAction SilentlyContinue)) { throw 'AGY_SWAP_CA_BUNDLE needs curl.exe, which was not found on PATH' }
  }

  $iwrParams = @{ UseBasicParsing = $true }
  if ($Insecure) {
    Write-Host '  [warn] TLS certificate checks are off. The checksum comes over the same connection, so it cannot detect a tampered download.' -ForegroundColor Yellow
    if (-not [string]::IsNullOrWhiteSpace($caBundle)) {
      Write-Host '  [warn] AGY_SWAP_INSECURE=1 ignores AGY_SWAP_CA_BUNDLE.' -ForegroundColor Yellow
    }
    if ($PSVersionTable.PSVersion.Major -ge 6) {
      $iwrParams['SkipCertificateCheck'] = $true
    } else {
      $prevCertCallback = [System.Net.ServicePointManager]::ServerCertificateValidationCallback
      $overrodeCertCallback = $true
      [System.Net.ServicePointManager]::ServerCertificateValidationCallback = {$true}
    }
  }

  function Save-ReleaseFile([string]$Uri, [string]$OutFile) {
    if (-not $useCaBundle) {
      Invoke-WebRequest -Uri $Uri -OutFile $OutFile @iwrParams
      return
    }
    # Company proxies often publish no revocation list, so an unreachable list is not an error.
    & curl.exe -fsSL --proto '=https' --proto-redir '=https' '--tlsv1.2' --ssl-revoke-best-effort --cacert $caBundle $Uri -o $OutFile
    if ($LASTEXITCODE -ne 0) { throw "curl.exe could not download $Uri (exit code $LASTEXITCODE)" }
  }

  $downloaded = $false
  $lastDownloadErr = $null
  foreach ($base in $bases) {
    try {
      Save-ReleaseFile "$base/checksums.txt" (Join-Path $tmp 'checksums.txt')
      Save-ReleaseFile "$base/$asset" (Join-Path $tmp $asset)
      $downloaded = $true
      break
    } catch {
      $lastDownloadErr = $_
    }
  }
  if (-not $downloaded) {
    throw $lastDownloadErr
  }

  $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { $_ -match "\s\*?$([regex]::Escape($asset))$" } | Select-Object -First 1
  if (-not $line) { throw "Checksum entry for $asset was not found" }
  $expected = ($line -split '\s+')[0].ToLowerInvariant()
  if ($expected -notmatch '^[a-f0-9]{64}$') { throw "Checksum entry for $asset is invalid" }
  $actual = (Get-FileHash (Join-Path $tmp $asset) -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($actual -ne $expected) { throw 'Checksum verification failed; installation aborted' }

  $shortHash = $expected.Substring(0, [Math]::Min(16, $expected.Length))
  Write-Host "  [ok] Cryptographic SHA-256 integrity verified: $shortHash..." -ForegroundColor Green

  $reportedVersion = (& (Join-Path $tmp $asset) --version | Out-String).Trim()
  $reportedExitCode = $LASTEXITCODE
  $versionFields = $reportedVersion -split '\s+'
  if ($reportedExitCode -ne 0 -or $versionFields.Length -lt 2 -or $versionFields[0] -cne 'agy-swap' -or $versionFields[1] -cne "v$Version") {
    throw "Downloaded binary reported an unexpected version: $reportedVersion"
  }
  Write-Host "  [ok] Binary self-test passed: $reportedVersion" -ForegroundColor Green

  $oldTarget = "$target.old"
  if (Test-Path $oldTarget) { Remove-Item $oldTarget -Force -ErrorAction SilentlyContinue }
  if (Test-Path $target) {
    Move-Item $target $oldTarget -Force
  }
  try {
    Move-Item (Join-Path $tmp $asset) $target -Force
    if (Test-Path $oldTarget) { Remove-Item $oldTarget -Force -ErrorAction SilentlyContinue }
  } catch {
    if ((Test-Path $oldTarget) -and -not (Test-Path $target)) {
      try { Move-Item $oldTarget $target -Force } catch {}
    }
    throw
  }
  Write-Host "  [ok] Installed binary to $target" -ForegroundColor Green

  $statuslineShim = Join-Path $TargetDir 'agy-statusline.exe'
  try {
    if (Test-Path $statuslineShim) { Remove-Item $statuslineShim -Force -ErrorAction SilentlyContinue }
    New-Item -ItemType SymbolicLink -Path $statuslineShim -Target $target -Force -ErrorAction Stop | Out-Null
    Write-Host "  [ok] Linked companion CLI at $statuslineShim" -ForegroundColor Green
  } catch {
    try {
      Copy-Item $target $statuslineShim -Force -ErrorAction Stop
      Write-Host "  [ok] Installed companion CLI copy at $statuslineShim" -ForegroundColor Green
    } catch {
      Write-Host "  [warn] Could not create companion agy-statusline.exe at $statuslineShim" -ForegroundColor Yellow
    }
  }

  $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
  if ([string]::IsNullOrWhiteSpace($userPath)) {
    [Environment]::SetEnvironmentVariable('Path', $TargetDir, 'User')
    Write-Host "  [ok] Added $TargetDir to user PATH" -ForegroundColor Green
  } elseif (($userPath -split ';') -notcontains $TargetDir) {
    [Environment]::SetEnvironmentVariable('Path', "$TargetDir;$userPath", 'User')
    Write-Host "  [ok] Added $TargetDir to user PATH" -ForegroundColor Green
  }
  if (($env:Path -split ';') -notcontains $TargetDir) {
    $env:Path = "$TargetDir;$env:Path"
  }

  $canonicalTarget = [System.IO.Path]::GetFullPath($target)
  $existingCmds = @(Get-Command agy-swap.exe -All -ErrorAction SilentlyContinue)
  foreach ($cmd in $existingCmds) {
    if ($cmd.Source -and ([System.IO.Path]::GetFullPath($cmd.Source) -ine $canonicalTarget) -and (Test-Path $cmd.Source)) {
      Write-Host "  [warn] Another agy-swap.exe exists on PATH at $($cmd.Source) (may shadow $target)" -ForegroundColor Yellow
    }
  }

  try { & $target --sync-session *> $null } catch {}
  $global:LASTEXITCODE = 0

  Write-Host "`nInstallation complete! Run 'agy-swap' to launch the interactive manager.`n" -ForegroundColor Green
} catch {
  Write-Host "`nError during installation: $_" -ForegroundColor Red
  Write-Host "If you are behind a corporate proxy or VPN with custom SSL inspection, try:" -ForegroundColor Yellow
  Write-Host "  1) Pass your company root PEM via curl: curl.exe --cacert C:\path\to\company-ca.pem -fsSL https://agy-swap.aklkbqx.com/install.ps1 -o install.ps1; `$env:AGY_SWAP_CA_BUNDLE='C:\path\to\company-ca.pem'; .\install.ps1" -ForegroundColor Gray
  Write-Host "  2) Compile via Go: go install github.com/aklkbqx/agy-swap/v3/cmd/agy-swap@latest" -ForegroundColor Gray
  Write-Host "  3) Last resort only (turns off TLS certificate checks; anyone on the network path could replace the download): `$env:AGY_SWAP_INSECURE='1'; .\install.ps1" -ForegroundColor Gray
  exit 1
} finally {
  if ($overrodeCertCallback) { [System.Net.ServicePointManager]::ServerCertificateValidationCallback = $prevCertCallback }
  if ($tmp -and (Test-Path $tmp)) { Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue }
}
