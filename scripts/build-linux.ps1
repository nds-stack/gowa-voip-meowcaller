<#
.SYNOPSIS
  Cross-compiles and signs the Linux amd64 gowa-voip-meowcaller worker and matching
  custom GOWA server binary into a separate staging folder (never touches /opt/gowa).
#>
param(
  [string]$Version = "0.3.0",
  [string]$GowaSrc = "D:\project\go-whatsapp-web-multidevice\src",
  [string]$OutDir  = "dist\vps-staging",
  [switch]$NewKey
)

$ErrorActionPreference = "Stop"

$repoRoot  = Split-Path -Parent $PSScriptRoot
$stageRoot = Join-Path $repoRoot $OutDir
$voipDir   = Join-Path $stageRoot "voip-$Version"
$workerBin = Join-Path $voipDir "gowa-voip-linux-amd64"
$gowaBin   = Join-Path $stageRoot "gowa-meowcaller-linux-amd64"
$keyPath   = Join-Path $stageRoot "worker.key"
$pubPath   = Join-Path $stageRoot "worker.pub.b64"

New-Item -ItemType Directory -Force -Path $voipDir | Out-Null

# 1. Cross-compile worker (linux/amd64, static CGO_ENABLED=0).
Write-Host "==> Building gowa-voip-linux-amd64 v$Version (GOOS=linux GOARCH=amd64 CGO_ENABLED=0)"
Push-Location $repoRoot
try {
  $env:GOOS = "linux"
  $env:GOARCH = "amd64"
  $env:CGO_ENABLED = "0"
  go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $workerBin ./cmd/gowa-voip
  if ($LASTEXITCODE -ne 0) { throw "worker build failed" }
} finally {
  Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
  Pop-Location
}

$workerSizeMB = [math]::Round((Get-Item $workerBin).Length / 1MB, 2)
if ((Get-Item $workerBin).Length -gt (32 * 1024 * 1024)) {
  throw "worker binary exceeds 32 MiB GOWA limit ($workerSizeMB MB)"
}

# 2. Keygen (if missing or -NewKey) and sign worker with GOWA's voip-sign tool.
Push-Location $GowaSrc
try {
  if ($NewKey -or -not (Test-Path $keyPath)) {
    Write-Host "==> Generating new Ed25519 keypair at $keyPath"
    $pub = (go run ./infrastructure/voip/cmd/sign keygen -out $keyPath).Trim()
    if ($LASTEXITCODE -ne 0 -or -not $pub) { throw "voip-sign keygen failed" }
    Set-Content -Path $pubPath -Value $pub -NoNewline
  } elseif (Test-Path $pubPath) {
    $pub = (Get-Content -Path $pubPath -Raw).Trim()
  } else {
    throw "worker.key exists without worker.pub.b64; re-run with -NewKey or provide worker.pub.b64"
  }

  Write-Host "==> Signing $workerBin"
  go run ./infrastructure/voip/cmd/sign sign -key $keyPath -bin $workerBin -version $Version -os linux -arch amd64
  if ($LASTEXITCODE -ne 0) { throw "voip-sign sign failed" }

  # 3. Cross-compile custom GOWA server with purego SQLite (CGO_ENABLED=0) and ldflags public key.
  Write-Host "==> Building gowa-meowcaller-linux-amd64 (GOOS=linux GOARCH=amd64 CGO_ENABLED=0 -tags purego)"
  $env:GOOS = "linux"
  $env:GOARCH = "amd64"
  $env:CGO_ENABLED = "0"
  $ld = "-s -w -X github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/voip.publicKey=$pub"
  go build -trimpath -tags purego -ldflags $ld -o $gowaBin .
  if ($LASTEXITCODE -ne 0) { throw "gowa build failed" }
} finally {
  Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
  Pop-Location
}

$gowaSizeMB = [math]::Round((Get-Item $gowaBin).Length / 1MB, 2)
$workerHash = (Get-FileHash $workerBin -Algorithm SHA256).Hash.ToLower()
$gowaHash   = (Get-FileHash $gowaBin -Algorithm SHA256).Hash.ToLower()

Write-Host ""
Write-Host "=== Staging artifacts ready (DO NOT overwrite /opt/gowa production!) ==="
Write-Host "Worker : $workerBin ($workerSizeMB MB, sha256=$workerHash)"
Write-Host "Manifest: $workerBin.json"
Write-Host "Sig    : $workerBin.sig"
Write-Host "GOWA   : $gowaBin ($gowaSizeMB MB, sha256=$gowaHash)"
Write-Host "PubKey : $pub"
Write-Host "PrivKey: $keyPath (KEEP PRIVATE, gitignored)"
