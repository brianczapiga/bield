# SPDX-License-Identifier: MIT
# A made-up Windows machine for agent.ps1, so its tests run where CIM doesn't. Dot-source it, then
# run the script: PowerShell finds these functions before the cmdlets of the same names.
#
# It has 4 cores, and between the two samples of the counters, one second apart, the CPU is 75%
# idle; chrome (two processes) uses 60% of the machine, the svchost that runs Dnscache and NlaSvc
# 2.5%, the kernel 1%, and newproc, which started in between, 5%.
#
# For the model runner tests, BIELD_TEST_LISTEN names a file of the listening TCP sockets, as
# "address port pid" lines, with 0 for no process, and BIELD_TEST_PROCS one of the processes, as
# "pid<TAB>parent pid<TAB>name<TAB>command line" lines, in place of the four below. Each time the
# sockets are listed, a line is added to BIELD_TEST_CALLS.

$global:FakeSample = @{}

# Fail while New-AgentRunspace collects the functions to copy into the worker.
if ($env:BIELD_TEST_RUNSPACE_FAIL) {
  function Get-ChildItem {
    if (Test-Path -LiteralPath $env:BIELD_TEST_RUNSPACE_FAIL) { throw 'Cannot enumerate functions' }
    Microsoft.PowerShell.Management\Get-ChildItem @args
  }
}

function Get-CimInstance {
  param([Parameter(Position = 0)][string]$ClassName, [string]$Filter, [string[]]$Property, [string]$Namespace)
  # The agent finds model runners in a runspace of its own, which has these functions but not this variable.
  if ($null -eq $global:FakeSample) { $global:FakeSample = @{} }
  $n = $global:FakeSample[$ClassName] = 1 + [int]$global:FakeSample[$ClassName]
  $at = [long]133000000000000000 + $n * 10000000
  $perf = { param($Name, $IDProcess, $Ticks, $Mem) [pscustomobject]@{
      Name = $Name; IDProcess = $IDProcess; PercentProcessorTime = [uint64]$Ticks; Timestamp_Sys100NS = [uint64]$at; WorkingSetPrivate = [uint64]$Mem
    } }
  switch ($ClassName) {
    'Win32_OperatingSystem' {
      [pscustomobject]@{
        Caption = 'Microsoft Windows 11 Pro'; Version = '10.0.26100'; TotalVisibleMemorySize = [uint64]16777216
        FreePhysicalMemory = [uint64]4194304; LastBootUpTime = (Get-Date).AddHours(-1)
      }
    }
    'Win32_ComputerSystem' { [pscustomobject]@{ NumberOfLogicalProcessors = [uint32]4; Model = 'Test PC ' } }
    'Win32_PerfRawData_PerfOS_Processor' {
      [pscustomobject]@{ Name = '_Total'; PercentProcessorTime = [uint64](50000000 + $n * 7500000); Timestamp_Sys100NS = [uint64]$at }
    }
    'Win32_PerfRawData_PerfProc_Process' {
      & $perf 'Idle' 0 ($n * 30000000) 8192
      & $perf '_Total' 0 ($n * 40000000) 999999999
      & $perf 'System' 4 (1000000 + $n * 400000) 155648
      & $perf 'chrome' 100 (90000000 + $n * 20000000) 314572800
      & $perf 'chrome#1' 101 (5000000 + $n * 4000000) 104857600
      & $perf 'svchost' 200 (3000000 + $n * 1000000) 10485760
      if ($n -gt 1) { & $perf 'newproc#2' 300 2000000 1048576 }
    }
    'Win32_Process' {
      $born = [datetime]::FromFileTimeUtc(10000000)
      if ($env:BIELD_TEST_OWNERS -and (Test-Path -LiteralPath "$env:BIELD_TEST_OWNERS.reused")) {
        $born = $born.AddSeconds(1)
      }
      if ($env:BIELD_TEST_PROCS) {
        foreach ($l in @(Get-Content -LiteralPath $env:BIELD_TEST_PROCS)) {
          $f = $l -split "`t"
          if ($f.Count -lt 4) { continue }
          [pscustomobject]@{
            Handle = $f[0]; ProcessId = [uint32]$f[0]; ParentProcessId = [uint32]$f[1]; Name = $f[2]
            CommandLine = $(if ($f[3]) { $f[3] } else { $null }); ExecutablePath = $null
          }
        }
        return
      }
      [pscustomobject]@{ Handle = '4'; CreationDate = [datetime]::FromFileTimeUtc(10000000); ProcessId = [uint32]4; Name = 'System'; CommandLine = $null; ExecutablePath = $null }
      [pscustomobject]@{ Handle = '100'; CreationDate = [datetime]::FromFileTimeUtc(10000000); ProcessId = [uint32]100; Name = 'chrome.exe'; CommandLine = '"C:\Program Files\Google\Chrome\Application\chrome.exe"'; ExecutablePath = 'C:\Program Files\Google\Chrome\Application\chrome.exe' }
      [pscustomobject]@{ Handle = '101'; CreationDate = $born; ProcessId = [uint32]101; Name = 'chrome.exe'; CommandLine = '"C:\Program Files\Google\Chrome\Application\chrome.exe" --type=renderer'; ExecutablePath = 'C:\Program Files\Google\Chrome\Application\chrome.exe' }
      [pscustomobject]@{ Handle = '200'; CreationDate = [datetime]::FromFileTimeUtc(10000000); ProcessId = [uint32]200; Name = 'svchost.exe'; CommandLine = 'C:\Windows\system32\svchost.exe -k NetworkService -p'; ExecutablePath = 'C:\Windows\system32\svchost.exe' }
    }
    'Win32_Service' {
      [pscustomobject]@{ Name = 'NlaSvc'; ProcessId = [uint32]200 }
      [pscustomobject]@{ Name = 'Dnscache'; ProcessId = [uint32]200 }
    }
    'Win32_PageFileUsage' { [pscustomobject]@{ AllocatedBaseSize = [uint32]2048; CurrentUsage = [uint32]512 } }
    'Win32_LogicalDisk' { [pscustomobject]@{ DeviceID = 'C:'; Size = [uint64]500GB; FreeSpace = [uint64]200GB } }
    'Win32_PerfFormattedData_Counters_ThermalZoneInformation' { [pscustomobject]@{ Temperature = [uint32]321 } }
    'Win32_Battery' { [pscustomobject]@{ EstimatedChargeRemaining = [uint16]80; BatteryStatus = [uint16]2 } }
    default { throw "Invalid class: $ClassName" }
  }
}

function Get-NetTCPConnection {
  param([string]$State)
  if (-not $env:BIELD_TEST_LISTEN) { throw 'No MSFT_NetTCPConnection objects found' }
  if ($env:BIELD_TEST_CALLS) { Add-Content -LiteralPath $env:BIELD_TEST_CALLS -Value $State }
  foreach ($l in @(Get-Content -LiteralPath $env:BIELD_TEST_LISTEN)) {
    $f = $l -split ' '
    if ($f.Count -lt 3) { continue }
    [pscustomobject]@{ LocalAddress = $f[0]; LocalPort = [uint16]$f[1]; OwningProcess = [uint32]$f[2]; State = 'Listen' }
  }
}

function Invoke-CimMethod {
  param($InputObject, [string]$MethodName, [uint32]$OperationTimeoutSec)
  if ($env:BIELD_TEST_SLOW_OWNER -and $InputObject.ProcessId -eq 101) { Start-Sleep -Milliseconds 1200 }
  if ($env:BIELD_TEST_STUCK_OWNER -and $InputObject.ProcessId -eq 101) {
    $elapsed = [Diagnostics.Stopwatch]::StartNew()
    while (Test-Path -LiteralPath $env:BIELD_TEST_STUCK_OWNER) {
      if ($OperationTimeoutSec -and $elapsed.Elapsed.TotalSeconds -ge $OperationTimeoutSec) { throw 'GetOwner timed out' }
      Start-Sleep -Milliseconds 50
    }
  }
  if ($env:BIELD_TEST_OWNERS) {
    Add-Content -LiteralPath $env:BIELD_TEST_OWNERS -Value $InputObject.ProcessId
    if ($InputObject.ProcessId -eq 101) {
      while (Test-Path -LiteralPath "$env:BIELD_TEST_OWNERS.block") { Start-Sleep -Milliseconds 50 }
      if ($InputObject.CreationDate.Second -eq 2) { return [pscustomobject]@{ ReturnValue = 0; User = 'bob' } }
    }
  }
  if ($InputObject.ProcessId -eq 4) { throw 'Access denied' }
  [pscustomobject]@{ ReturnValue = 0; User = 'alice' }
}

function Get-ItemProperty {
  param([Parameter(Position = 0)][string]$Path)
  [pscustomobject]@{ DisplayVersion = '24H2'; UBR = 2605 }
}

# Only the threads tests give Get-Process a machine. The second PID was reused.
function Get-Process {
  param([string[]]$Name, [string]$ErrorAction)
  if ($env:BIELD_TEST_NODE) {
    [pscustomobject]@{ Id = 4102; ProcessName = 'node'; StartTime = [datetime]::FromFileTimeUtc(510500200) }
  }
  if ($env:BIELD_TEST_CLAUDE) {
    [pscustomobject]@{ Id = 4102; ProcessName = 'claude'; StartTime = [datetime]::FromFileTimeUtc(510500200) }
    [pscustomobject]@{ Id = 4103; ProcessName = 'claude'; StartTime = [datetime]::FromFileTimeUtc(1) }
  }
  if ($env:BIELD_TEST_CODEX) {
    [pscustomobject]@{ Id = [int]$env:BIELD_TEST_CODEX; ProcessName = 'codex'; StartTime = [datetime]::FromFileTimeUtc(123) }
  }
}

# Stop at the same point in each round, after checkpointing and before HTTP.
if ($env:BIELD_TEST_PAUSE_CODING) {
  function ConvertTo-Json {
    param($InputObject, [int]$Depth, [switch]$Compress)
    if ($InputObject -is [Collections.IDictionary]) {
      foreach ($reader in 'sessions','threads') {
        if ($InputObject.Contains($reader)) {
          $path = Join-Path $env:BIELD_TEST_PAUSE_CODING $reader
          [IO.File]::WriteAllText("$path.started", [string][Threading.Thread]::CurrentThread.Priority)
          try { Start-Sleep -Seconds 60 } finally { [IO.File]::WriteAllText("$path.stopped", '') }
        }
      }
    }
    Microsoft.PowerShell.Utility\ConvertTo-Json @PSBoundParameters
  }
}
