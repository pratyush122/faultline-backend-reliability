$ErrorActionPreference = 'Stop'

# Configures D:-first directories and environment variables for Faultline development on Windows.
$dirs = @(
  'D:\tools\gh\bin',
  'D:\tools\gh-config',
  'D:\tools\go\bin',
  'D:\caches\go-path',
  'D:\caches\go-mod',
  'D:\caches\go-build',
  'D:\caches\npm',
  'D:\caches\pip',
  'D:\tmp'
)
foreach ($d in $dirs) {
  New-Item -ItemType Directory -Force -Path $d | Out-Null
}

$envVars = @{
  GH_CONFIG_DIR    = 'D:\tools\gh-config'
  GOPATH           = 'D:\caches\go-path'
  GOMODCACHE       = 'D:\caches\go-mod'
  GOCACHE          = 'D:\caches\go-build'
  npm_config_cache = 'D:\caches\npm'
  PIP_CACHE_DIR    = 'D:\caches\pip'
  TMP              = 'D:\tmp'
  TEMP             = 'D:\tmp'
}
foreach ($kv in $envVars.GetEnumerator()) {
  [Environment]::SetEnvironmentVariable($kv.Key, $kv.Value, 'User')
  Set-Item -Path "Env:\$($kv.Key)" -Value $kv.Value
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
foreach ($bin in @('D:\tools\gh\bin', 'D:\tools\go\bin')) {
  if (($userPath -split ';') -notcontains $bin) {
    $userPath = if ([string]::IsNullOrWhiteSpace($userPath)) { $bin } else { "$userPath;$bin" }
  }
}
[Environment]::SetEnvironmentVariable('Path', $userPath, 'User')

if (Get-Command go -ErrorAction SilentlyContinue) {
  go run ./cmd/faultline doctor
} else {
  Write-Host "Go is not yet in PATH for this terminal. Restart your shell or run D:\tools\go\bin\go.exe."
}
