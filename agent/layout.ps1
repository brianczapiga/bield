# SPDX-License-Identifier: MIT
# Where the agent lives on a Windows machine and what runs it. The hub puts this at the top of
# install.ps1 and uninstall.ps1, so they agree. Like layout.sh, it's text the hub pastes in, not a
# script of its own.
$Name = 'bield-agent'
# The agent runs as SYSTEM, so its folder is in Program Files, where only administrators can
# change anything, and the installer locks it down further: only SYSTEM and administrators can
# read the secret in env.
$Dir = Join-Path $env:ProgramFiles $Name
$AgentFile = Join-Path $Dir 'agent.ps1'
$Conf = Join-Path $Dir 'env'
# Windows PowerShell 5.1, which every Windows 10 and 11 has, even when this runs in PowerShell 7.
$PowerShellExe = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'

# Windows PowerShell 5.1 only offers TLS 1.2 when asked.
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
[Net.ServicePointManager]::Expect100Continue = $false

function Fail([string]$Message) {
  [Console]::Error.WriteLine($Message)
  exit 1
}

function Test-Admin {
  $id = [Security.Principal.WindowsIdentity]::GetCurrent()
  (New-Object Security.Principal.WindowsPrincipal $id).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

# Stop-Agent stops the agent's scheduled task and deletes it. It's fine if there's no such task.
function Stop-Agent {
  $task = Get-ScheduledTask -TaskName $Name -ErrorAction SilentlyContinue
  if ($task) {
    Stop-ScheduledTask -TaskName $Name -ErrorAction SilentlyContinue
    Unregister-ScheduledTask -TaskName $Name -Confirm:$false
  }
}

# Invoke-Hub sends a request to Bield with a bearer token, and returns its status and body, or
# $null if Bield couldn't be reached. Bield refuses requests without an X-Bield header.
function Invoke-Hub([string]$Method, [string]$Url, [string]$Token) {
  $resp = $null
  try {
    $req = [Net.HttpWebRequest]::Create($Url)
    $req.Method = $Method
    $req.Timeout = 30000
    $req.Headers.Add('Authorization', "Bearer $Token")
    $req.Headers.Add('X-Bield', 'agent')
    if ($Method -eq 'POST') { $req.ContentLength = 0 }
    $resp = $req.GetResponse()
  } catch {
    $e = $_.Exception
    while ($e -and -not ($e -is [Net.WebException])) { $e = $e.InnerException }
    if ($e) { $resp = $e.Response }
    if (-not $resp) { return $null }
  }
  try {
    $reader = New-Object IO.StreamReader($resp.GetResponseStream(), [Text.Encoding]::UTF8)
    @{ Status = [int]$resp.StatusCode; Body = $reader.ReadToEnd() }
  } catch {
    $null
  } finally {
    $resp.Close()
  }
}

# Read-Conf returns the settings in env, as agent.ps1 reads them.
function Read-Conf {
  $settings = @{}
  if (Test-Path -LiteralPath $Conf -PathType Leaf) {
    foreach ($line in Get-Content -LiteralPath $Conf -Encoding UTF8) {
      if ($line -match '^\s*([A-Z_]+)=(.*)$') { $settings[$Matches[1]] = $Matches[2].Trim() }
    }
  }
  $settings
}
