$ErrorActionPreference = 'Stop'

Write-Host "Cleaning temporary build artifacts..."
foreach ($p in @('bin', 'coverage.txt', 'coverage.html')) {
  if (Test-Path $p) {
    Remove-Item -Recurse -Force $p
    Write-Host "Removed $p"
  }
}

if (Get-Command docker -ErrorAction SilentlyContinue) {
  go run ./cmd/faultline cleanup
} else {
  Write-Host "Docker not installed; skipping container cleanup."
}
