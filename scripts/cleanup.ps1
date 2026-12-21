$ErrorActionPreference = 'Stop'

Write-Host "Cleaning temporary build artifacts..."
foreach ($p in @('bin', 'coverage.txt', 'coverage.html')) {
  if (Test-Path $p) {
    Remove-Item -Recurse -Force $p
    Write-Host "Removed $p"
  }
}

if (Get-Command docker -ErrorAction SilentlyContinue) {
  Write-Host "Docker is installed; label-based sandbox janitor will be added in Phase 2 (faultline.managed=true)."
} else {
  Write-Host "Docker not installed; skipping container cleanup."
}
