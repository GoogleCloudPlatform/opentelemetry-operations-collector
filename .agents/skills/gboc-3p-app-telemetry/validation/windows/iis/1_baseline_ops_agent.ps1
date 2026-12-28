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

# Phase 1 (baseline) on the Windows test VM: IIS + the Ops Agent with its IIS receivers
# (iis_access logs and the iis v2 metrics receiver, as in the Ops Agent's IIS integration test).
# Usage (PowerShell, as administrator): .\1_baseline_ops_agent.ps1
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

Write-Output "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
if (Get-Service otelcol-google -ErrorAction SilentlyContinue) {
  Stop-Service otelcol-google -Force -ErrorAction SilentlyContinue
}

if (-not (Get-WindowsFeature Web-Server).Installed) {
  Write-Output "== Installing IIS"
  Install-WindowsFeature -Name Web-Server -IncludeManagementTools | Out-Null
}
Import-Module WebAdministration
Start-WebSite -Name "Default Web Site" -ErrorAction SilentlyContinue
$iisVersion = (Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\InetStp').VersionString
$os = (Get-CimInstance Win32_OperatingSystem).Caption
Write-Output "== IIS $iisVersion on $os"
$fields = (Get-WebConfigurationProperty -PSPath 'MACHINE/WEBROOT/APPHOST' -Filter 'system.applicationHost/sites/siteDefaults/logFile' -Name logExtFileFlags)
Write-Output "== W3C log fields: $fields"

if (-not (Get-Service google-cloud-ops-agent -ErrorAction SilentlyContinue)) {
  Write-Output "== Installing the Ops Agent"
  (New-Object Net.WebClient).DownloadFile("https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.ps1", "${env:UserProfile}\add-google-cloud-ops-agent-repo.ps1")
  Invoke-Expression "${env:UserProfile}\add-google-cloud-ops-agent-repo.ps1 -AlsoInstall" | Out-Null
}

# IIS receivers, as in the Ops Agent's IIS integration test. The v2 receiver has its own ID, so the
# built-in v1 receiver (agent.googleapis.com/iis/*) keeps running too; the comparison only looks at
# workload.googleapis.com/iis.* and the iis_access log.
$config = @"
metrics:
  receivers:
    iis_v2:
      type: iis
      receiver_version: 2
  service:
    pipelines:
      iispipeline:
        receivers:
          - iis_v2
logging:
  receivers:
    iis_access:
      type: iis_access
  service:
    pipelines:
      iis:
        receivers:
          - iis_access
"@
Set-Content -Path 'C:\Program Files\Google\Cloud Operations\Ops Agent\config\config.yaml' -Value $config -Encoding ascii
Set-Service google-cloud-ops-agent -StartupType Automatic
# A freshly installed agent may still be starting; wait until it is running before restarting it.
(Get-Service google-cloud-ops-agent).WaitForStatus('Running', '00:03:00')
Start-Sleep -Seconds 10
Write-Output ("PHASE1_START=" + (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ"))
for ($i = 0; $i -lt 5; $i++) {
  try { Restart-Service google-cloud-ops-agent -Force; break } catch { Start-Sleep -Seconds 15 }
}
(Get-Service google-cloud-ops-agent).WaitForStatus('Running', '00:03:00')
Start-Sleep -Seconds 30
$ver = (Get-Package -Name 'google-cloud-ops-agent*' -ErrorAction SilentlyContinue | Select-Object -First 1).Version
if (-not $ver) { $ver = (& googet installed google-cloud-ops-agent 2>$null | Select-String 'google-cloud-ops-agent').ToString() }
Write-Output "== Ops Agent $ver"
Get-Service google-cloud-ops-agent* | Format-Table -AutoSize Name, Status | Out-String | Write-Output
