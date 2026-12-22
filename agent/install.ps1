# SPDX-License-Identifier: MIT
# Installs the Bield agent on Windows: agent.ps1 in Program Files, and a scheduled task that runs it
# as SYSTEM from boot, whoever is logged in, and starts it again if it stops. It needs PowerShell as
# administrator. The hub serves this script only for a valid enrollment code, which Add agent on its
# Agents page makes, in a command that runs it in Windows PowerShell.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$ServerUrl = __SERVER_URL__
# The code works on one machine, for an hour. The agent trades it for a secret of its own.
$Code = __CODE__

__LAYOUT__

# Before enrolling, so a machine the agent can't run on isn't left enrolled, with one heartbeat and
# then silence.
if (-not (Test-Admin)) {
  Fail 'Run this in PowerShell as administrator: the agent runs from boot as a scheduled task, which only an administrator can set up.'
}
if (-not (Get-Command Register-ScheduledTask -ErrorAction SilentlyContinue)) {
  Fail "This version of Windows has no ScheduledTasks module, which the agent's scheduled task needs."
}

[Console]::Out.WriteLine("Enrolling this machine with $ServerUrl ...")
$res = Invoke-Hub 'POST' "$ServerUrl/api/agent/enroll" $Code
if (-not $res) { Fail "Couldn't reach $ServerUrl." }
if ($res.Status -ne 200) {
  # Bield's errors look like {"error":"..."}.
  $msg = $res.Body.Trim()
  if ($msg -match '^\{"error":"(.*)"\}$') { $msg = $Matches[1] }
  Fail "Bield didn't enroll this machine (HTTP $($res.Status)): $msg"
}
if ($res.Body.Trim() -notmatch '^\{"secret":"([A-Z2-7]+)"\}$') { Fail "Bield's answer has no secret in it: $($res.Body)" }
$Secret = $Matches[1]

# The agent that runs now, if this is an update, would report with its old secret, which no longer
# works.
Stop-Agent

if (-not (Test-Path -LiteralPath $Dir -PathType Container)) { New-Item -ItemType Directory -Path $Dir | Out-Null }
# Only SYSTEM and administrators, whatever the folder allowed before.
$acl = New-Object Security.AccessControl.DirectorySecurity
$acl.SetAccessRuleProtection($true, $false)
foreach ($sid in 'S-1-5-18', 'S-1-5-32-544') {
  $who = New-Object Security.Principal.SecurityIdentifier $sid
  $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule $who, 'FullControl', 'ContainerInherit, ObjectInherit', 'None', 'Allow'))
}
(Get-Item -LiteralPath $Dir).SetAccessControl($acl)

$ascii = New-Object Text.ASCIIEncoding
$agentScript = @'
__AGENT_SCRIPT__
'@
[IO.File]::WriteAllText($AgentFile, $agentScript, $ascii)
# The rename replaces an older env in one step.
$settings = "SERVER_URL=$ServerUrl`r`nSECRET=$Secret`r`nINTERVAL=15`r`n"
# Keep an administrator's choice of profiles and scan intervals when updating.
$old = Read-Conf
foreach ($key in 'BIELD_SESSION_HOMES', 'SESSIONS_INTERVAL', 'THREADS_INTERVAL', 'SESSIONS_DAYS') {
  if ($old[$key]) { $settings += "$key=$($old[$key])`r`n" }
}
[IO.File]::WriteAllText("$Conf.new", $settings, [Text.Encoding]::UTF8)
Move-Item -LiteralPath "$Conf.new" -Destination $Conf -Force

[Console]::Out.WriteLine('Sending the first heartbeat ...')
$env:BIELD_AGENT_CONF = $Conf
# What the agent writes to stderr would stop this script, as an error, while stderr goes elsewhere,
# as over SSH.
$ErrorActionPreference = 'Continue'
& $PowerShellExe -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $AgentFile -Once 2>&1 | ForEach-Object { [Console]::Out.WriteLine([string]$_) }
$sent = $LASTEXITCODE -eq 0
$ErrorActionPreference = 'Stop'
if (-not $sent) {
  Fail 'The first heartbeat failed, so the agent isn''t running. Fix what it says above, and run the install command again: it works on this machine until an hour after Bield made it.'
}

# A quote in a path becomes two, inside the single quotes of the command.
$q = { param($s) $s -replace "'", "''" }
$command = "`$env:BIELD_AGENT_CONF = '$(& $q $Conf)'; & '$(& $q $AgentFile)'; exit `$LASTEXITCODE"
$action = New-ScheduledTaskAction -Execute $PowerShellExe -Argument "-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command `"$command`"" -WorkingDirectory $Dir
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount
# No time limit, as the agent runs until the machine shuts down, and another try every minute if
# the task fails.
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable `
  -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew
Register-ScheduledTask -TaskName $Name -Description "Bield agent (heartbeats to $ServerUrl)" -Action $action -Trigger $trigger `
  -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $Name
[Console]::Out.WriteLine("Installed the scheduled task $Name, which runs the agent as SYSTEM from boot.")
if (-not $old.BIELD_SESSION_HOMES) {
  [Console]::Out.WriteLine("To watch Claude Code or Codex, set BIELD_SESSION_HOMES in $Conf to the profiles to read and restart the task.")
}
[Console]::Out.WriteLine('Done. This machine will appear as reporting on the dashboard within a few seconds.')
