# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Phase 2 on the Windows test VM: stop the Ops Agent and run GBOC with an IIS config.
# Installs GBOC the way the otelcol-google googet package does (service "otelcol-google",
# binary in C:\Program Files\Google\OpenTelemetry Collector\bin) unless it is already installed.
# Usage (PowerShell, as administrator): .\2_start_gboc.ps1 <config file in this folder>
#        (this folder must also hold otelcol-google.exe the first time)
param([Parameter(Mandatory = $true)][string]$Config)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$installDir = 'C:\Program Files\Google\OpenTelemetry Collector'
$exe = Join-Path $installDir 'bin\otelcol-google.exe'
$cfg = Join-Path $installDir 'config.yaml'

Write-Output "== Stopping the Ops Agent"
Get-Service google-cloud-ops-agent* | Stop-Service -Force -ErrorAction SilentlyContinue
Set-Service google-cloud-ops-agent -StartupType Disabled
Write-Output ("OPS_AGENT_STOPPED_AT=" + (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ"))
if (Get-Service otelcol-google -ErrorAction SilentlyContinue) { Stop-Service otelcol-google -Force }
Start-Sleep -Seconds 10   # let anything the Ops Agent was still sending arrive first

if (-not (Test-Path $exe) -or (Test-Path (Join-Path $here 'otelcol-google.exe'))) {
  Write-Output "== Installing the GBOC binary"
  New-Item -ItemType Directory -Force -Path (Join-Path $installDir 'bin') | Out-Null
  Copy-Item (Join-Path $here 'otelcol-google.exe') $exe -Force
}
& $exe --version
Copy-Item (Join-Path $here $Config) $cfg -Force
& $exe validate "--config=$cfg"
if ($LASTEXITCODE -ne 0) { throw "config not valid: $Config" }
Write-Output "== config valid: $Config"

if (-not (Get-Service otelcol-google -ErrorAction SilentlyContinue)) {
  New-Service -Name otelcol-google -DisplayName 'Google-Built OpenTelemetry Collector' `
    -BinaryPathName "`"$exe`" --config=`"$cfg`"" -StartupType Automatic | Out-Null
  & sc.exe failure otelcol-google reset= 86400 actions= restart/1000 | Out-Null
}
# TEST ONLY: forget read positions -> the logs are read again from the start
Remove-Item -Recurse -Force 'C:\ProgramData\otelcol-google\iis' -ErrorAction SilentlyContinue
Write-Output ("GBOC_STARTING_AT=" + (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ"))
Start-Service otelcol-google
Start-Sleep -Seconds 20
Write-Output ("== GBOC status: " + (Get-Service otelcol-google).Status)
try {
  Get-WinEvent -FilterHashtable @{LogName = 'Application'; ProviderName = 'otelcol-google'; StartTime = (Get-Date).AddMinutes(-1)} -ErrorAction Stop |
    Where-Object { $_.Message -match '(warn|error)' -and $_.Message -notmatch 'alias is deprecated' } |
    Select-Object -First 8 | ForEach-Object { $_.Message.Substring(0, [Math]::Min(230, $_.Message.Length)) }
} catch {
  Write-Output "== (no otelcol-google events in the Application log)"
}
