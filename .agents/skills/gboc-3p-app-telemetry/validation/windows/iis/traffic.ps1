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

# Same IIS traffic for both runs. Usage: .\traffic.ps1 <tag>   (tag = opsagent | gboc)
# Gives different kinds of access log lines and metric changes: pages found and not found, a query
# string, a referer and user agent, POST (rejected 405), HEAD, and a 403.
param([Parameter(Mandatory = $true)][string]$Tag)
$ErrorActionPreference = 'Continue'
$U = 'http://localhost'
$codes = @()
foreach ($p in @('/', '/iisstart.png', "/?run=$Tag", "/no/such/page-$Tag", "/forbidden?something=$Tag")) {
  $codes += (& curl.exe -s -o NUL -w '%{http_code}' "$U$p")
}
$codes += (& curl.exe -s -o NUL -w '%{http_code}' -A "Mozilla/5.0 (gboc-test $Tag)" -e "http://example.com/$Tag" "$U/?ref=$Tag")
$codes += (& curl.exe -s -o NUL -w '%{http_code}' -X POST --data "run=$Tag" "$U/")
$codes += (& curl.exe -s -o NUL -w '%{http_code}' -I "$U/")
$codes += (& curl.exe -s -o NUL -w '%{http_code}' "$U/web.config")
Write-Output ("== traffic '$Tag': " + ($codes -join ' '))
# IIS buffers log lines; write them out now.
& netsh http flush logbuffer | Out-Null
Start-Sleep -Seconds 2
Write-Output ("== traffic '$Tag' sent at " + (Get-Date).ToUniversalTime().ToString("HH:mm:ss") + "Z")
Get-ChildItem 'C:\inetpub\logs\LogFiles\W3SVC1' | Sort-Object LastWriteTime | Select-Object -Last 2 | Format-Table -AutoSize Name, Length | Out-String | Write-Output
