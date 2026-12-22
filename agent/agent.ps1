# SPDX-License-Identifier: MIT
# Bield agent for Windows: sends a metrics heartbeat to the hub every INTERVAL seconds, the same
# heartbeat as agent.sh. Runs on Windows PowerShell 5.1, which comes with Windows, and reads
# everything from CIM and the performance counters it serves, so it needs no modules.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File agent.ps1 -Print
#
# -Print (or --print) shows the heartbeat and sends nothing. -Once (or --once) sends one and
# says what the hub answered. -SessionsPrint and -ThreadsPrint show AI usage and live threads
# for the configured homes without sending them. -InferencePrint (or --inference-print) shows the report of the
# model runners on this machine, as agent.sh --inference-print does, and sends nothing. With
# none, it sends one every INTERVAL seconds. A reading that fails is left null, as agent.sh does,
# so a counter one machine lacks never stops the heartbeat.

$ErrorActionPreference = 'Stop'

# Keep in step with AGENT_VERSION in agent.sh.
$AgentVersion = '1.7.0'

$Mode = 'loop'
foreach ($a in $args) {
  switch -Regex ($a) {
    '^--?print$' { $Mode = 'print' }
    '^--?once$' { $Mode = 'once' }
    '^--?sessions-?print$' { $Mode = 'sessions-print' }
    '^--?threads-?print$' { $Mode = 'threads-print' }
    '^--?inference-?print$' { $Mode = 'inference-print' }
    default {
      [Console]::Error.WriteLine("unknown option: $a (use -Print, -Once, -SessionsPrint, -ThreadsPrint or -InferencePrint)")
      exit 2
    }
  }
}

# Each background reader runs at most one round at a time. Its runspace and cache belong to
# it alone, so a slow first scan never blocks the heartbeat or another reader.
function New-AgentReader($Name) {
  @{
    Name = $Name; On = $false; Next = [datetime]::MinValue; Backoff = [datetime]::MinValue
    Sent = ''; Refused = ''; Want = $false; Beat = $null; Job = $null; Runspace = $null; Cache = @{}
    Stopping = (New-Object System.Collections.Generic.List[object])
  }
}
$Inf = New-AgentReader inference
$Sessions = New-AgentReader sessions
$Threads = New-AgentReader threads

# Runs Read and returns what it gives, or $null if it fails.
function Read-Value([scriptblock]$Read) {
  try { & $Read } catch { $null }
}

# Writes Value as JSON. Text keeps to ASCII, with every other character escaped, so the console's
# code page can't change it, and control characters become spaces, as in agent.sh.
function Write-Json([System.Text.StringBuilder]$Sb, $Value) {
  $inv = [Globalization.CultureInfo]::InvariantCulture
  if ($null -eq $Value) {
    [void]$Sb.Append('null')
  } elseif ($Value -is [bool]) {
    [void]$Sb.Append($(if ($Value) { 'true' } else { 'false' }))
  } elseif ($Value -is [string] -or $Value -is [char]) {
    [void]$Sb.Append('"')
    foreach ($c in ([string]$Value).ToCharArray()) {
      $n = [int]$c
      if ($c -eq '"') { [void]$Sb.Append('\"') }
      elseif ($c -eq '\') { [void]$Sb.Append('\\') }
      elseif ($n -eq 13) { }
      elseif ($n -lt 32 -or $n -eq 127) { [void]$Sb.Append(' ') }
      elseif ($n -gt 126) { [void]$Sb.Append('\u' + $n.ToString('x4', $inv)) }
      else { [void]$Sb.Append($c) }
    }
    [void]$Sb.Append('"')
  } elseif ($Value -is [Collections.IDictionary]) {
    [void]$Sb.Append('{')
    $first = $true
    foreach ($k in $Value.Keys) {
      if (-not $first) { [void]$Sb.Append(',') }
      $first = $false
      Write-Json $Sb ([string]$k)
      [void]$Sb.Append(':')
      Write-Json $Sb $Value[$k]
    }
    [void]$Sb.Append('}')
  } elseif ($Value -is [Collections.IEnumerable]) {
    [void]$Sb.Append('[')
    $first = $true
    foreach ($v in $Value) {
      if (-not $first) { [void]$Sb.Append(',') }
      $first = $false
      Write-Json $Sb $v
    }
    [void]$Sb.Append(']')
  } elseif ($Value -is [decimal]) {
    [void]$Sb.Append($Value.ToString('0.######', $inv))
  } elseif ($Value -is [double] -or $Value -is [single]) {
    if ([double]::IsNaN($Value) -or [double]::IsInfinity($Value)) { [void]$Sb.Append('null') }
    else { [void]$Sb.Append($Value.ToString('0.##', $inv)) }
  } else {
    [void]$Sb.Append(([IFormattable]$Value).ToString($null, $inv))
  }
}

function New-AgentRunspace {
  # The functions of this script, and any a test defined in place of a cmdlet.
  $iss = [Management.Automation.Runspaces.InitialSessionState]::CreateDefault()
  foreach ($f in @(Get-ChildItem Function: | Where-Object { $_.ScriptBlock.File -and -not $_.Module })) {
    $iss.Commands.Add((New-Object Management.Automation.Runspaces.SessionStateFunctionEntry -ArgumentList $f.Name, $f.Definition))
  }
  $rs = [runspacefactory]::CreateRunspace($iss)
  try { $rs.Open() } catch { $rs.Dispose(); throw }
  $rs
}

# GetOwner can take seconds for each process. Run one batch at a time, for at most the
# 24 processes going into the report. The cache belongs to the heartbeat, not the worker.
$Owners = @{ Names = @{}; Found = [Collections.Concurrent.ConcurrentQueue[object]]::new(); Job = $null; Runspace = $null }

function Find-Owners($Batch, $Found) {
  foreach ($p in $Batch) {
    $user = Read-Value { (Invoke-CimMethod -InputObject $p -MethodName GetOwner -OperationTimeoutSec 5 -ErrorAction Stop).User }
    if ($user) { $Found.Enqueue(@{ Id = [int]$p.ProcessId; Start = $p.CreationDate; User = [string]$user }) }
  }
}

function Receive-Owners {
  $j = $Owners.Job
  if ($j -and $j.Handle.IsCompleted) {
    try { [void]$j.PS.EndInvoke($j.Handle) } catch { Write-Log "process owners: $_" }
    $j.PS.Dispose()
    $Owners.Job = $null
  }
  # Pick up completed lookups even if a later one is still waiting for WMI.
  $name = $null
  while ($Owners.Found.TryDequeue([ref]$name)) { $Owners.Names[$name.Id] = $name }
}

function Update-Owners($Selected, $Info) {
  Receive-Owners
  # A PID can be reused even while GetOwner is running. Keep an answer only as long as
  # the same start time is still in the process list.
  foreach ($id in @($Owners.Names.Keys)) {
    if ($Info[$id].CreationDate -ne $Owners.Names[$id].Start) { $Owners.Names.Remove($id) }
  }
  if ($Owners.Job) { return }
  $batch = @(foreach ($r in $Selected) {
    $p = $Info[$r.Pid]
    if ($p.CreationDate -and -not $Owners.Names.ContainsKey($r.Pid)) { $p }
  })
  if (-not $batch.Count) { return }
  # A one-shot run has no later heartbeat to pick up the batch.
  if ($Mode -ne 'loop') {
    Find-Owners $batch $Owners.Found
    Receive-Owners
    return
  }
  $ps = $null
  try {
    if (-not $Owners.Runspace) { $Owners.Runspace = New-AgentRunspace }
    $ps = [powershell]::Create()
    $ps.Runspace = $Owners.Runspace
    [void]$ps.AddCommand('Find-Owners').AddArgument($batch).AddArgument($Owners.Found)
    $Owners.Job = @{ PS = $ps; Handle = $ps.BeginInvoke() }
  } catch {
    if ($ps) { $ps.Dispose() }
    if ($Owners.Runspace) { $Owners.Runspace.Dispose(); $Owners.Runspace = $null }
    Write-Log "process owners: $_"
  }
}

# The processes, grouped as agent.sh groups them: the heaviest 12 groups and 12 processes by CPU
# and by memory, from two samples of the performance counters a second apart. CPU is a share of
# the whole machine, and memory is the private working set, as Task Manager shows it.
function Get-Usage($Before, $After, $Processes, [int]$Cores) {
  $prev = @{}
  foreach ($r in $Before) { $prev[[int]$r.IDProcess] = $r }
  $info = @{}
  foreach ($p in $Processes) { if ($p) { $info[[int]$p.ProcessId] = $p } }
  $services = @{}
  foreach ($s in @(Read-Value { Get-CimInstance Win32_Service -Filter "State='Running'" -Property Name, ProcessId })) {
    if (-not $s -or -not $s.ProcessId) { continue }
    $id = [int]$s.ProcessId
    if (-not $services.ContainsKey($id)) { $services[$id] = New-Object System.Collections.Generic.List[string] }
    $services[$id].Add([string]$s.Name)
  }
  $span = [long]@($After)[0].Timestamp_Sys100NS - [long]@($Before)[0].Timestamp_Sys100NS
  $most = [double]$span * [math]::Max(1, $Cores)

  $rows = New-Object System.Collections.Generic.List[object]
  foreach ($r in $After) {
    $id = [int]$r.IDProcess
    # Idle and _Total, which aren't processes.
    if ($id -eq 0) { continue }
    $ticks = [long]$r.PercentProcessorTime
    $old = $prev[$id]
    # Not in the first sample: it started in between, so all its time counts.
    if ($old -and [long]$old.PercentProcessorTime -le $ticks) { $ticks -= [long]$old.PercentProcessorTime }
    $cpu = 0.0
    if ($most -gt 0) { $cpu = [math]::Min(100.0, 100.0 * $ticks / $most) }
    $p = $info[$id]
    $exe = if ($p) { [string]$p.Name } else { [string]$r.Name -replace '#\d+$', '' }
    $name = $exe -replace '\.exe$', ''
    $cmd = "[$name]"
    if ($p -and $p.CommandLine) { $cmd = [string]$p.CommandLine }
    elseif ($p -and $p.ExecutablePath) { $cmd = [string]$p.ExecutablePath }
    if ($id -eq 4 -or $exe -ceq 'Registry' -or $exe -ceq 'Memory Compression' -or $exe -ceq 'Secure System') {
      $group = 'kernel:Kernel'
    } elseif ($services.ContainsKey($id)) {
      $group = 'service:' + (($services[$id] | Sort-Object) -join ', ')
    } else {
      $group = 'other:' + $name
    }
    $rows.Add([pscustomobject]@{
        Index = $rows.Count; Pid = $id; Name = $name; Cpu = $cpu; Mem = [long]$r.WorkingSetPrivate
        Group = $group; Cmd = $cmd
      })
  }

  $groups = [ordered]@{}
  foreach ($r in $rows) {
    if (-not $groups.Contains($r.Group)) {
      $groups[$r.Group] = [pscustomobject]@{ Index = $groups.Count; Key = $r.Group; Cpu = 0.0; Mem = [long]0; N = 0; Names = @{} }
    }
    $g = $groups[$r.Group]
    $g.Cpu += $r.Cpu; $g.Mem += $r.Mem; $g.N++
    if (-not $g.Names.ContainsKey($r.Name)) { $g.Names[$r.Name] = [pscustomobject]@{ Name = $r.Name; Cpu = 0; Mem = [long]0 } }
    $g.Names[$r.Name].Cpu += [math]::Floor($r.Cpu * 10)
    $g.Names[$r.Name].Mem += $r.Mem
  }
  $groupList = @($groups.Values)

  $out = [ordered]@{ groups = (New-Object System.Collections.Generic.List[object]); procs = (New-Object System.Collections.Generic.List[object]) }
  $chosen = @{}
  foreach ($by in 'Cpu', 'Mem') {
    $groupList | Where-Object { $_.$by -gt 0 } | Sort-Object $by -Descending | Select-Object -First 12 | ForEach-Object { $chosen[$_.Index] = $true }
  }
  foreach ($g in $groupList) {
    if (-not $chosen[$g.Index]) { continue }
    $top = @($g.Names.Values | Sort-Object @{ Expression = 'Cpu'; Descending = $true }, @{ Expression = 'Mem'; Descending = $true } |
        Select-Object -First 3 | ForEach-Object { $_.Name })
    $out.groups.Add(@($g.Key, [math]::Round($g.Cpu, 2), $g.Mem, $g.N, $top))
  }
  $chosen = @{}
  foreach ($by in 'Cpu', 'Mem') {
    $rows | Where-Object { $_.$by -gt 0 } | Sort-Object $by -Descending | Select-Object -First 12 | ForEach-Object { $chosen[$_.Index] = $true }
  }
  Update-Owners @($rows | Where-Object { $chosen[$_.Index] }) $info
  $tc = 0.0; $tm = [long]0
  foreach ($r in $rows) {
    $tc += $r.Cpu; $tm += $r.Mem
    if (-not $chosen[$r.Index]) { continue }
    $user = [string]$Owners.Names[$r.Pid].User
    $cmd = $r.Cmd
    if ($cmd.Length -gt 160) { $cmd = $cmd.Substring(0, 160) }
    $out.procs.Add(@($r.Pid, $r.Name, $user, [math]::Round($r.Cpu, 2), $r.Mem, $r.Group, $cmd))
  }
  $out.total = @([math]::Round($tc, 2), $tm, $rows.Count)
  $out
}

# The network interface the default route goes out of, and the bytes it has received and sent.
function Get-NetTotals {
  $index = Read-Value {
    (Get-CimInstance -Namespace root/StandardCimv2 MSFT_NetRoute -Filter "DestinationPrefix='0.0.0.0/0'" |
        Sort-Object RouteMetric | Select-Object -First 1).InterfaceIndex
  }
  $best = $null
  $routed = $null
  foreach ($n in [Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces()) {
    if ($n.OperationalStatus -ne 'Up' -or $n.NetworkInterfaceType -eq 'Loopback') { continue }
    $ip = $n.GetIPProperties()
    $i = Read-Value { $ip.GetIPv4Properties().Index }
    if ($null -ne $index -and $i -eq $index) { $best = $n; break }
    # Without the route table, the first interface with an IPv4 gateway.
    if (-not $routed) {
      foreach ($gw in $ip.GatewayAddresses) {
        if ($gw.Address.AddressFamily -eq 'InterNetwork' -and -not $gw.Address.Equals([Net.IPAddress]::Any)) { $routed = $n; break }
      }
    }
  }
  if (-not $best) { $best = $routed }
  if ($best) {
    $st = $best.GetIPStatistics()
    [long]$st.BytesReceived
    [long]$st.BytesSent
  }
}

function Get-Payload {
  $os = Read-Value { Get-CimInstance Win32_OperatingSystem }
  $cs = Read-Value { Get-CimInstance Win32_ComputerSystem }
  $cores = [Environment]::ProcessorCount
  if ($cs -and $cs.NumberOfLogicalProcessors) { $cores = [int]$cs.NumberOfLogicalProcessors }

  # CPU, for the machine and for each process, over one second.
  $cpuQuery = { Get-CimInstance Win32_PerfRawData_PerfOS_Processor -Filter "Name='_Total'" -Property Name, PercentProcessorTime, Timestamp_Sys100NS }
  $procQuery = { Get-CimInstance Win32_PerfRawData_PerfProc_Process -Property Name, IDProcess, PercentProcessorTime, Timestamp_Sys100NS, WorkingSetPrivate }
  $cpu1 = Read-Value $cpuQuery
  $procs1 = @(Read-Value $procQuery)
  if ($cpu1 -or $procs1[0]) { Start-Sleep -Seconds 1 }
  $cpu2 = Read-Value $cpuQuery
  $procs2 = @(Read-Value $procQuery)
  $cpu = $null
  if ($cpu1 -and $cpu2) {
    $span = [long]$cpu2.Timestamp_Sys100NS - [long]$cpu1.Timestamp_Sys100NS
    if ($span -gt 0) {
      $idle = ([long]$cpu2.PercentProcessorTime - [long]$cpu1.PercentProcessorTime) / [double]$span
      $cpu = [math]::Round([math]::Min(100, [math]::Max(0, 100 * (1 - $idle))), 1)
    }
  }
  $processes = @(Read-Value { Get-CimInstance Win32_Process -Property Handle, ProcessId, CreationDate, Name, CommandLine, ExecutablePath })
  $usage = $null
  if ($procs1[0] -and $procs2[0]) { $usage = Read-Value { Get-Usage $procs1 $procs2 $processes $cores } }

  $memUsed = $null; $memTotal = $null; $uptime = $null; $osVersion = ''; $kernel = ''
  if ($os) {
    $memTotal = [long]$os.TotalVisibleMemorySize * 1024
    $memUsed = $memTotal - [long]$os.FreePhysicalMemory * 1024
    $uptime = [long]((Get-Date) - $os.LastBootUpTime).TotalSeconds
    $osVersion = ([string]$os.Caption).Trim() -replace '^Microsoft ', ''
    $kernel = [string]$os.Version
  }
  # Windows 10 and later name their feature update (24H2) and patch level (UBR) only here.
  $cv = Read-Value { Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion' }
  if ($cv) {
    if ($osVersion -and $cv.PSObject.Properties['DisplayVersion']) { $osVersion += ' ' + $cv.DisplayVersion }
    if ($kernel -and $cv.PSObject.Properties['UBR']) { $kernel += '.' + $cv.UBR }
  }

  $swapTotal, $swapUsed = Read-Value {
    $t = [long]0; $u = [long]0
    foreach ($f in @(Get-CimInstance Win32_PageFileUsage)) { $t += [long]$f.AllocatedBaseSize; $u += [long]$f.CurrentUsage }
    $t * 1MB
    $u * 1MB
  }
  $diskTotal, $diskUsed = Read-Value {
    $d = Get-CimInstance Win32_LogicalDisk -Filter "DeviceID='$($env:SystemDrive)'"
    if ($d -and $d.Size) {
      [long]$d.Size
      [long]$d.Size - [long]$d.FreeSpace
    }
  }
  $netRx, $netTx = Read-Value { Get-NetTotals }

  $temp = Read-Value {
    $k = (@(Get-CimInstance Win32_PerfFormattedData_Counters_ThermalZoneInformation) | Measure-Object Temperature -Maximum).Maximum
    if ($k -gt 0) { [math]::Round($k - 273.15, 1) }
  }
  $battery = Read-Value {
    $b = @(Get-CimInstance Win32_Battery)
    if ($b.Count -gt 0) {
      $status = @($b | ForEach-Object { [int]$_.BatteryStatus })
      [ordered]@{
        pct = [int]($b | Measure-Object EstimatedChargeRemaining -Average).Average
        # 6 to 9 are kinds of charging, and 1, 4 and 5 mean it runs on the battery.
        charging = @($status | Where-Object { $_ -ge 6 -and $_ -le 9 }).Count -gt 0
        onAc = @($status | Where-Object { $_ -ne 1 -and $_ -ne 4 -and $_ -ne 5 }).Count -gt 0
      }
    }
  }

  $arch = $env:PROCESSOR_ARCHITEW6432
  if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
  switch ([string]$arch) {
    'AMD64' { $arch = 'x86_64' }
    'ARM64' { $arch = 'aarch64' }
    'x86' { $arch = 'i686' }
  }
  $procCount = $null
  if ($processes[0]) { $procCount = $processes.Count }

  $beat = [ordered]@{
    v = 1
    agentVersion = $AgentVersion
    hostname = [string](Read-Value { [Net.Dns]::GetHostName() })
    os = 'windows'
    osVersion = [string]$osVersion
    kernel = [string]$kernel
    model = [string](Read-Value { ([string]$cs.Model).Trim() })
    arch = [string]$arch
    metrics = [ordered]@{
      cpu = $cpu
      cores = $cores
      # Windows has no load average.
      load = @($null, $null, $null)
      memUsed = $memUsed
      memTotal = $memTotal
      swapUsed = $swapUsed
      swapTotal = $swapTotal
      diskUsed = $diskUsed
      diskTotal = $diskTotal
      netRxTotal = $netRx
      netTxTotal = $netTx
      temp = $temp
      battery = $battery
      uptime = $uptime
      procs = $procCount
    }
    usage = $usage
  }
  if ($Threads.On -and $Threads.Beat) { $beat.threads = $Threads.Beat }
  # While the hub finds model runners, the hash of the last report it took, as agent.sh sends it.
  if ($Inf -and $Inf.On -and $null -ne $Inf.Beat) { $beat.inference = [ordered]@{ v = 1; hash = [string]$Inf.Beat } }
  $sb = New-Object System.Text.StringBuilder
  Write-Json $sb $beat
  $sb.ToString()
}

function Write-Log([string]$Message) {
  [Console]::Error.WriteLine((Get-Date -Format 'yyyy-MM-dd HH:mm:ss') + ' ' + $Message)
}

# POSTs Body, which is JSON, to Url as this agent, and returns the HTTP status and the answer:
# Status is 0 and Failed 'reach' when the hub didn't answer, and 'read' when its answer broke off.
function Invoke-AgentPost([string]$Url, [byte[]]$Body, [int]$Timeout, [string]$Key) {
  $resp = $null
  try {
    $req = [Net.HttpWebRequest]::Create($Url)
    $req.Method = 'POST'
    $req.Timeout = $Timeout
    $req.ReadWriteTimeout = $Timeout
    $req.ContentType = 'application/json'
    # Bield refuses POSTs without an X-Bield header, which pages on other sites can't send.
    $req.Headers.Add('Authorization', "Bearer $Key")
    $req.Headers.Add('X-Bield', 'agent')
    $req.ContentLength = $Body.Length
    $stream = $req.GetRequestStream()
    $stream.Write($Body, 0, $Body.Length)
    $stream.Close()
    $resp = $req.GetResponse()
  } catch {
    $e = $_.Exception
    while ($e -and -not ($e -is [Net.WebException])) { $e = $e.InnerException }
    if ($e) { $resp = $e.Response }
    if (-not $resp) { return @{ Status = 0; Failed = 'reach'; Text = '' } }
  }
  $code = [int]$resp.StatusCode
  # An answer can break off halfway, which counts as not reaching the hub, as with curl in agent.sh.
  # Windows PowerShell's .NET Framework doesn't throw when it does, and hands back what came, so
  # compare it with the length the hub promised.
  try {
    $buf = New-Object IO.MemoryStream
    $resp.GetResponseStream().CopyTo($buf)
    if ($resp.ContentLength -ge 0 -and $buf.Length -ne $resp.ContentLength) { throw 'the answer broke off' }
    $text = [Text.Encoding]::UTF8.GetString($buf.ToArray())
  } catch {
    return @{ Status = 0; Failed = 'read'; Text = '' }
  } finally {
    $resp.Close()
  }
  @{ Status = $code; Failed = ''; Text = $text }
}

# Sends one heartbeat and returns whether the hub took it. If it didn't, says why on stderr, with
# what the hub answered, and leaves the HTTP status in $script:Status. The answer also says whether
# to find model runners, and whether the hub wants their report again.
function Send-Heartbeat {
  $script:Status = 0
  $body = [Text.Encoding]::UTF8.GetBytes((Get-Payload))
  $a = Invoke-AgentPost "$ServerUrl/api/agent/heartbeat" $body 10000 $Secret
  if ($a.Failed -eq 'reach') {
    Write-Log "heartbeat failed: couldn't reach $ServerUrl"
    return $false
  }
  if ($a.Failed) {
    Write-Log "heartbeat failed: couldn't read the answer from $ServerUrl"
    return $false
  }
  $text = $a.Text
  $script:Status = $a.Status
  $success = $script:Status -ge 200 -and $script:Status -lt 300
  if ($success -or $text.Contains('"coding":{"enabled":') -or @(401, 403, 409) -contains $script:Status) {
    $Sessions.On = $Threads.On = $text.Contains('"coding":{"enabled":true') -and @(401, 403, 409) -notcontains $script:Status
    if (-not $Sessions.On -and -not $Sessions.Cleared) { $Sessions.ClearDisk = $true }
    $Sessions.Cleared = -not $Sessions.On
    if ($Threads.On -and $text.Contains('"threads":{"report":true')) { $Threads.Want = $true }
  }
  if ($success) {
    # A hub older than agent 1.7.0 never says to find them.
    $Inf.On = $text.Contains('"inference":{"enabled":true')
    if ($Inf.On -and $text.Contains('"inference":{"enabled":true,"report":true')) { $Inf.Want = $true }
    return $true
  }
  if (@(401, 403, 409) -contains $script:Status) { $Inf.On = $false }
  # Bield's errors look like {"error":"..."}, and may have the coding key after the message.
  $msg = $text
  if ($text -match '^\{"error":"(.*?)"(,"coding":\{[^}]*\})?\}$') { $msg = $Matches[1] }
  Write-Log "heartbeat failed with HTTP $($script:Status): $msg"
  $false
}

# Finding the model runners on this machine, as agent.sh does it: agent/testdata/inference/README.md
# says what each runner answers, and the order the probe asks in. It lists the listening TCP ports
# and the processes, and sends a few GETs to 127.0.0.1 (or ::1) on the likely ports, with no key, a
# 2 s limit and no proxy, that change nothing and load no model. A process's command line is only
# matched in memory, never kept or printed. Windows has no systemd units, and Docker Desktop's
# runners are found by the ports they publish, with no container name. INFERENCE_PORTS, the usual
# ports, is for tests. These functions run in a runspace of their own too (Start-AgentRound),
# so they read no variable of the script.

# A reply's JSON as agent.sh's INF_FLAT has it: one (path, value) pair for each value, such as
# (.data[0].id, "llama3.2:3b"), the value as its JSON text, and an empty object or array as {} or
# []. The body is read a byte to a character, and its tokens are those of agent.sh's grep, so a
# reply that isn't JSON gives the same pairs as there.
function ConvertTo-InfPairs([string]$Text) {
  $pairs = New-Object 'System.Collections.Generic.List[string[]]'
  $first = New-Object 'System.Collections.Generic.Dictionary[string,string]'
  $tokens = [regex]::Matches($Text, '"(?:[^"\\\n]|\\.)*"|[\[\]{}:,]|[^\[\]{}:," \t\n\v\f\r]+')
  $d = 0; $ty = @{ 0 = '' }; $pa = @{}; $n = @{}; $wk = @{}; $ky = @{}; $has = @{}
  foreach ($m in $tokens) {
    $t = $m.Value
    if ($t -ceq '{' -or $t -ceq '[') {
      $p = ''
      if ($d) { $p = $pa[$d] + $(if ($ty[$d] -ceq '{') { '.' + $ky[$d] } else { '[' + $n[$d] + ']' }); $has[$d] = $true }
      $d++; $ty[$d] = $t; $pa[$d] = $p; $n[$d] = 0; $wk[$d] = ($t -ceq '{'); $has[$d] = $false
      continue
    }
    if ($t -ceq '}' -or $t -ceq ']') {
      $path = $null; $v = $null
      if ($d -and -not $has[$d]) { $path = $pa[$d]; $v = $(if ($ty[$d] -ceq '{') { '{}' } else { '[]' }) }
      if ($d) { $d-- }
      if ($null -eq $path) { continue }
    } elseif ($t -ceq ',') {
      if ($ty[$d] -ceq '[') { $n[$d]++ } else { $wk[$d] = $true }
      continue
    } elseif ($t -ceq ':') {
      continue
    } elseif ($d -and $ty[$d] -ceq '{' -and $wk[$d]) {
      $ky[$d] = $(if ($t.Length -ge 2) { $t.Substring(1, $t.Length - 2) } else { '' })
      $wk[$d] = $false
      continue
    } else {
      $path = ''
      if ($d) { $path = $pa[$d] + $(if ($ty[$d] -ceq '{') { '.' + $ky[$d] } else { '[' + $n[$d] + ']' }); $has[$d] = $true }
      $v = $t
    }
    $pairs.Add([string[]]@($path, $v))
    if (-not $first.ContainsKey($path)) { $first[$path] = $v }
  }
  @{ Pairs = $pairs; First = $first }
}

# GETs Url, as agent.sh's inf_get: St is the status, '000' when the headers didn't come in 2 s, the
# body didn't come in 2 s more, or the body was over 1 MiB, and 'hub' for Bield's own hub.
function Get-InfReply([string]$Url) {
  $r = @{ St = '000'; Server = ''; Type = ''; Body = ''; Pairs = $null; First = $null }
  $req = $null; $resp = $null
  try {
    $req = [Net.HttpWebRequest]::Create($Url)
    $req.Method = 'GET'
    $req.Timeout = 2000
    $req.ReadWriteTimeout = 2000
    $req.AllowAutoRedirect = $false
    $req.KeepAlive = $false
    $req.Proxy = $null
    $req.Accept = 'application/json'
    # The 2 s are the runner's: the first request of a Windows PowerShell process also loads
    # System.Net, which can take that long on a busy machine, and a busy machine can also leave this
    # process waiting seconds after the answer came. So what has already come counts however late
    # the wait returns, and the body's 2 s start once the headers are in.
    $task = $req.GetResponseAsync()
    $done = $true
    try { $done = $task.Wait(2000) } catch { }
    if (-not $done -and -not $task.IsCompleted) { throw 'timed out' }
    if ($task.IsFaulted) {
      $e = $task.Exception
      while ($e -and -not ($e -is [Net.WebException])) { $e = $e.InnerException }
      if ($e) { $resp = $e.Response }
      if (-not $resp) { throw 'no answer' }
    } else {
      $resp = $task.Result
    }
    if ($resp.ContentLength -gt 1048576) { throw 'too big' }
    $stream = $resp.GetResponseStream()
    $buf = New-Object IO.MemoryStream
    $chunk = New-Object byte[] 65536
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($true) {
      $left = 2000 - $clock.ElapsedMilliseconds
      $read = $stream.ReadAsync($chunk, 0, $chunk.Length)
      $done = $true
      try { $done = $read.IsCompleted -or ($left -gt 0 -and $read.Wait([int]$left)) -or $read.IsCompleted } catch { throw 'broke off' }
      if (-not $done) { throw 'timed out' }
      if ($read.Result -le 0) { break }
      $buf.Write($chunk, 0, $read.Result)
      if ($buf.Length -gt 1048576) { throw 'too big' }
    }
    $r.St = ([int]$resp.StatusCode).ToString('000', [Globalization.CultureInfo]::InvariantCulture)
    if ($resp.Headers.AllKeys -contains 'X-Bield') { $r.St = 'hub' }
    $r.Server = [string]$resp.Headers['Server']
    $r.Type = ([string]$resp.ContentType).TrimStart(' ')
    $r.Body = [Text.Encoding]::GetEncoding(28591).GetString($buf.ToArray())
  } catch {
    $r.St = '000'; $r.Body = ''
  } finally {
    if ($r.St -ceq '000' -and $req) { try { $req.Abort() } catch { } }
    if ($resp) { try { $resp.Close() } catch { } }
  }
  $f = ConvertTo-InfPairs $r.Body
  $r.Pairs = $f.Pairs; $r.First = $f.First
  $r
}

# A value of a reply, such as .data[0].id, as JSON, or '' when it has none.
function Get-InfValue($Reply, [string]$Path) {
  $v = $null
  if ($Reply -and $Reply.First -and $Reply.First.TryGetValue($Path, [ref]$v)) { return $v }
  ''
}

# GETs a path, and returns the reply if it is a 200 with JSON that has a value at Key.
function Test-InfHas([string]$Base, [string]$Path, [string]$Key) {
  $g = Get-InfReply ($Base + $Path)
  if ($g.St -ceq '200' -and $g.Type -like 'application/json*' -and (Get-InfValue $g $Key) -cne '') { return $g }
  $null
}

# A JSON string at most Max characters long, of printable ASCII with no backslash, or ''.
function Get-InfStr([string]$S, [int]$Max) {
  if ($S -cmatch '^"[ -~]*"$' -and -not $S.Contains('\') -and $S.Length -le $Max + 2) { return $S }
  ''
}

# A model's ID, a JSON string, as the report has it, or '' to leave the model out. An ID that is a
# path, which can name the user, is cut to its file name, as agent.sh does: one starting with /,
# ./, ../ or ~, or with a / and ending in a model file's extension. On Windows a path can also
# start with a drive letter and a /, as in C:/Users/name/models/Qwen3-8B, and has a backslash in
# it when it starts with C:\, \\ (a share), .\ or ..\, so any ID with a backslash is cut too.
# Other IDs with a /, such as Qwen/Qwen3-8B, are names.
function Get-InfModelId([string]$Raw) {
  if ($Raw -cnotmatch '^"[ -~]*"$' -or $Raw.Length -gt 258) { return '' }
  $s = $Raw.Substring(1, $Raw.Length - 2)
  # \\ is JSON for a backslash, which the cut below leaves out; an ID with any other escape is
  # left out, as Get-InfStr does.
  if (($s -creplace '\\\\', '').Contains('\')) { return '' }
  $slash = $s.IndexOfAny([char[]]'/\') -ge 0
  if ($s -cmatch '^(/|\.\.?/|~|[A-Za-z]:/)' -or $s.Contains('\') -or ($slash -and $s.ToLowerInvariant() -cmatch '\.(gguf|bin|safetensors|llamafile)$')) {
    if ($slash) { $s = $s -creplace '.*[\\/]', '' } else { $s = '' }
  }
  if ($s -ceq '') { return '' }
  '"' + $s + '"'
}

# The models of a list (Base is .data or .models) as the report has them, at most 200, and how
# many more there were, as agent.sh's INF_LIST. Ps is Ollama's /api/ps, the loaded ones.
function Get-InfModels($List, [string]$Base, [string]$Kind, $Ps) {
  $up = New-Object 'System.Collections.Generic.HashSet[string]'
  if ($Ps) { foreach ($p in $Ps.Pairs) { if ($p[0] -cmatch '^\.models\[[0-9]+\]\.name$') { [void]$up.Add($p[1]) } } }
  $sep = [string][char]28
  $order = New-Object 'System.Collections.Generic.List[string]'
  $known = New-Object 'System.Collections.Generic.HashSet[string]'
  $v = New-Object 'System.Collections.Generic.Dictionary[string,string]'
  $prefix = $Base + '['
  foreach ($p in $List.Pairs) {
    if (-not $p[0].StartsWith($prefix, [StringComparison]::Ordinal)) { continue }
    $k = $p[0].Substring($prefix.Length)
    $i = $k -creplace '\].*', ''
    $k = $k -creplace '^[0-9]+\]\.?', ''
    if ($known.Add($i)) { $order.Add($i) }
    if ($k.StartsWith('capabilities[', [StringComparison]::Ordinal)) { $k = 'cap' + $p[1] }
    $v[$i + $sep + $k] = $p[1]
  }
  $get = { param($i, $k) $x = $null; if ($v.TryGetValue($i + $sep + $k, [ref]$x)) { $x } else { '' } }
  $one = { foreach ($x in $args) { if ($x -cne '') { return $x } }; '' }
  $num = { param($x) if ($x -cmatch '^[0-9]+$') { $x } else { '' } }
  $sb = New-Object System.Text.StringBuilder
  [void]$sb.Append('[')
  $c = 0; $left = 0
  $seen = New-Object 'System.Collections.Generic.HashSet[string]'
  foreach ($i in $order) {
    $id = Get-InfModelId (& $one (& $get $i 'id') (& $get $i 'name'))
    if ($id -ceq '' -or (& $get $i 'remote_model') -cne '' -or (& $get $i 'owned_by') -ceq '"remote"') { continue }
    if (-not $seen.Add($id)) { continue }
    if ($c -ge 200) { $left++; continue }
    $s = & $one (& $get $i 'state') (& $get $i 'status.value')
    $t = & $get $i 'type'
    if ($Kind -ceq 'ollama') { $st = $(if ($up.Contains((& $get $i 'name'))) { 'loaded' } else { 'available' }) }
    elseif ($s -cne '') { $st = $(if ($s -ceq '"loaded"') { 'loaded' } else { 'available' }) }
    elseif (@('localai', 'jan', 'mlx-lm', 'docker-model-runner', 'lemonade', 'tabbyapi', 'llama-swap') -ccontains $Kind) { $st = 'available' }
    elseif ($Kind -ceq 'openai') { $st = '' }
    else { $st = 'loaded' }
    if ((& $get $i 'cap"embedding"') -cne '' -or $t -ceq '"embeddings"') { $ty = 'embedding' }
    elseif ((& $get $i 'cap"vision"') -cne '' -or $t -ceq '"vlm"') { $ty = 'vision' }
    elseif ((& $get $i 'cap"completion"') -cne '' -or $t -ceq '"llm"') { $ty = 'text' }
    else { $ty = '' }
    if ($c) { [void]$sb.Append(',') }
    $c++
    [void]$sb.Append('{"id":').Append($id)
    if ($st) { [void]$sb.Append(',"state":"').Append($st).Append('"') }
    if ($ty) { [void]$sb.Append(',"type":"').Append($ty).Append('"') }
    $x = & $num (& $one (& $get $i 'details.context_length') (& $get $i 'max_model_len') (& $get $i 'max_context_length'))
    if ($x) { [void]$sb.Append(',"ctx":').Append($x) }
    if ($Kind -ceq 'ollama') { $x = & $num (& $get $i 'size') } else { $x = '' }
    if ($x) { [void]$sb.Append(',"size":').Append($x) }
    $x = Get-InfStr (& $one (& $get $i 'details.quantization_level') (& $get $i 'quantization')) 120
    if ($x -cne '' -and $x -cne '""') { [void]$sb.Append(',"quant":').Append($x) }
    [void]$sb.Append('}')
  }
  [void]$sb.Append(']')
  @($sb.ToString(), $left)
}

# The ports to probe, at most 30: those of a runner's process first, then the usual ports. A port
# that only listens on another address, or that a runner's own helper holds, is left out.
function Get-InfCandidates([string]$Ports) {
  # Processes that serve models, by their command lines, and those whose children on other ports
  # are their own helpers, by their names.
  $runner = 'ollama|lm ?studio|llmster|vllm|sglang|llama-server|llamafile|llama-swap|local-?ai|text-generation-(router|launcher|webui)|jan-desktop|koboldcpp|xinference|mlx_lm|tabbyapi|aphrodite|sonar serve|lmdeploy|model-runner|mlc_llm|lemond|lemonade'
  $owner = '^(ollama|lemond|lemonade|llama-swap|llama-server|jan|model-runner)'
  $usual = " $Ports "
  $par = @{}; $run = @{}; $own = @{}; $names = @{}
  foreach ($p in @(Read-Value { Get-CimInstance Win32_Process -Property ProcessId, ParentProcessId, Name, CommandLine })) {
    if (-not $p) { continue }
    $id = [int]$p.ProcessId
    $name = [string]$p.Name -replace '\.exe$', ''
    $names[$id] = $name
    $par[$id] = [int]$p.ParentProcessId
    # Another user's process has no command line for a user that isn't an administrator.
    if (($name + ' ' + [string]$p.CommandLine).ToLowerInvariant() -cmatch $runner) { $run[$id] = $true }
    if ($name.ToLowerInvariant() -cmatch $owner) { $own[$id] = $true }
  }
  $found = New-Object System.Collections.Generic.List[int]
  $bind = @{}; $ip4 = @{}; $pids = @{}; $listens = @{}
  foreach ($c in @(Read-Value { Get-NetTCPConnection -State Listen })) {
    if (-not $c) { continue }
    $port = [int]$c.LocalPort
    if ($port -lt 1 -or $port -gt 65535) { continue }
    $h = [string]$c.LocalAddress -replace '%.*$', ''
    if ($h -cmatch '^127\.' -or $h -cmatch '^::ffff:127\.') { $b = 'loopback'; $v4 = $true }
    elseif ($h -ceq '::1') { $b = 'loopback'; $v4 = $false }
    elseif ($h -ceq '0.0.0.0') { $b = 'all'; $v4 = $true }
    elseif ($h -ceq '::') { $b = 'all'; $v4 = $false }
    else { continue }
    if (-not $bind.ContainsKey($port)) { $found.Add($port) }
    if ($b -ceq 'all' -or -not $bind.ContainsKey($port)) { $bind[$port] = $b }
    if ($v4) { $ip4[$port] = $true }
    $q = [int]$c.OwningProcess
    if ($q -gt 0) {
      $listens[$q] = $true
      if (-not $pids.ContainsKey($port)) { $pids[$port] = $q }
    }
  }
  $out = New-Object System.Collections.Generic.List[object]
  foreach ($p in $found) {
    $q = 0
    if ($pids.ContainsKey($p)) { $q = $pids[$p] }
    if ($q -and $par.ContainsKey($q) -and $own[$par[$q]] -and $listens[$par[$q]]) { continue }
    $r = [bool]($q -and $run[$q])
    if (-not $r -and -not $usual.Contains(" $p ")) { continue }
    $nm = [string]$names[$q] -creplace '[^ -~]', '?'
    if ($nm.Length -gt 120) { $nm = $nm.Substring(0, 120) }
    $out.Add([pscustomobject]@{
        Other = $(if ($r) { 0 } else { 1 }); Port = $p; Host = $(if ($ip4[$p]) { '127.0.0.1' } else { '[::1]' })
        Bind = $bind[$p]; Pid = $q; Name = $nm
      })
  }
  $out | Sort-Object Other, Port | Select-Object -First 30
}

# Names a server that the model list didn't, with GETs that need no key, or returns '' for a proxy
# or chat app that can forward to paid cloud APIs, as agent.sh's inf_name.
function Get-InfName([string]$Base, [string]$Status, [string]$Hint, [int]$Other) {
  $kind = ''
  $key = $Status -ceq 'needs-key'
  if (($g = Test-InfHas $Base '/api/extra/version' '.result') -and (Get-InfValue $g '.result') -ceq '"KoboldCpp"') {
    $kind = 'aphrodite'
    if ($Hint -ceq 'koboldcpp') { $kind = 'koboldcpp' }
  } elseif (Test-InfHas $Base '/.well-known/localai.json' '.endpoints.models') { $kind = 'localai' }
  elseif (($g = Test-InfHas $Base '/.well-known/serviceinfo' '.software.name') -and (Get-InfValue $g '.software.name') -ceq '"TabbyAPI"') { $kind = 'tabbyapi' }
  elseif (Test-InfHas $Base '/lmstudio-greeting' '.lmstudio') { $kind = 'lmstudio' }
  elseif (Test-InfHas $Base '/v1/cluster/auth' '.auth') { $kind = 'xinference' }
  elseif (Test-InfHas $Base '/props' '.build_info') { $kind = 'llama-server' }
  elseif ($key -and ($g = Test-InfHas $Base '/version' '.version') -and $g.Pairs.Count -eq 1) { $kind = 'vllm' }
  elseif ($key -and ($g = Test-InfHas $Base '/live' '.status') -and (Get-InfValue $g '.status') -ceq '"ok"') { $kind = 'lemonade' }
  elseif ($key -and ($g = Test-InfHas $Base '/openapi.json' '.info.title')) {
    if ((Get-InfValue $g '.info.title') -ceq '"Jan API Server Endpoints"') { $kind = 'jan' }
    elseif (@($g.Pairs | Where-Object { $_[0].StartsWith('.paths./v1/internal/', [StringComparison]::Ordinal) }).Count) { $kind = 'text-generation-webui' }
    elseif (@($g.Pairs | Where-Object { $_[0].StartsWith('.paths./microserving/', [StringComparison]::Ordinal) }).Count) { $kind = 'mlc-llm' }
  }
  if ($kind) { return $kind }
  if (($g = Test-InfHas $Base '/health/liveliness' '') -and (Get-InfValue $g '') -ceq '"I''m alive!"') { return '' }
  if (($g = Test-InfHas $Base '/api/config' '.name') -and (Get-InfValue $g '.name').Contains('Open WebUI')) { return '' }
  if (Test-InfHas $Base '/api/ping' '.online') { return '' }
  $kind = 'openai'
  if (@('koboldcpp', 'mlx-lm', 'nim') -ccontains $Hint) { $kind = $Hint }
  # Any web app answers 401 or 403, so one that nothing named counts only for a runner's process.
  if ($Status -ceq 'up' -or $Other -eq 0) { return $kind }
  ''
}

# Probes one port, in the README's order, and returns its runner, as JSON, and how many of its
# models were left out, or nothing if it isn't one.
function Get-InfRunner($C) {
  $base = "http://$($C.Host):$($C.Port)"
  $kind = ''; $status = 'up'; $hint = ''; $ver = ''; $ps = $null
  $g = Get-InfReply "$base/info"
  if ($g.St -ceq '000' -or $g.St -ceq 'hub') { return }
  if ($g.Server -clike 'llama.cpp*') { $hint = 'llama-server' }
  elseif ($g.Server -clike 'KoboldCppServer*') { $hint = 'koboldcpp' }
  elseif ($g.Server -clike 'BaseHTTP*') { $hint = 'mlx-lm' }
  elseif ($g.Server -clike 'nginx*') { $hint = 'nim' }
  if ((Get-InfValue $g '.router') -ceq '"text-generation-router"') {
    # TGI's GET / is its health check, which can run a generation.
    $kind = 'tgi'; $ver = Get-InfValue $g '.version'
  } else {
    $g = Get-InfReply "$base/"
    if ($g.St -ceq 'hub') { return }
    $line = ($g.Body -split "`n", 2)[0]
    if ($line.StartsWith('Ollama is running', [StringComparison]::Ordinal)) { $kind = 'ollama' }
    elseif ($line.StartsWith('Docker Model Runner is running', [StringComparison]::Ordinal)) { $kind = 'docker-model-runner' }
    elseif ($line.StartsWith('"SGLang is running"', [StringComparison]::Ordinal)) { $kind = 'sglang' }
  }
  if ($kind -ceq 'ollama') {
    $ps = Get-InfReply "$base/api/ps"
    $list = Get-InfReply "$base/api/tags"
    if ($list.St -cne '200') { return }
  } else {
    $list = Get-InfReply "$base/v1/models"
    if ($list.St -ceq '401' -or $list.St -ceq '403') { $status = 'needs-key' }
    elseif ($list.St -ceq '200') { if (((Get-InfValue $list '.data') + (Get-InfValue $list '.data[0].id')) -ceq '') { return } }
    else { return }
    $owned = Get-InfValue $list '.data[0].owned_by'
    $created = Get-InfValue $list '.data[0].created'
    if (-not $kind -and $status -ceq 'up') {
      switch -CaseSensitive ($owned) {
        '"organization_owner"' { $kind = 'lmstudio' }
        '"vllm"' { $kind = $(if ($hint -ceq 'nim') { 'nim' } else { 'vllm' }) }
        { @('"sglang"', '"lmdeploy"', '"lemonade"', '"koboldcpp"', '"llama-swap"', '"xinference"') -ccontains $_ } { $kind = $owned.Trim('"') }
        { @('"sonar"', '"aphrodite"') -ccontains $_ } { $kind = 'aphrodite' }
        '"MLC-LLM"' { $kind = 'mlc-llm' }
        '"docker"' { $kind = 'docker-model-runner' }
        '"llamacpp"' { $kind = 'llama-server' }
        { @('"llama.cpp"', '"mlx"', '"remote"') -ccontains $_ } { if ($created -ceq '1') { $kind = 'jan' } }
        '"user"' { if ($created -ceq '0') { $kind = 'text-generation-webui' } }
        '"tabbyAPI"' { $kind = 'tabbyapi' }
        # GPT4All, left for later.
        '"humanity"' { return }
      }
    } elseif (-not $kind) {
      if ($hint -ceq 'llama-server') { $kind = 'llama-server' }
      elseif ((Get-InfValue $list '.src') -ceq '"llama-swap"') { $kind = 'llama-swap' }
      elseif ((Get-InfValue $list '.message') -ceq '"Unauthorized."' -and (Get-InfValue $list '.object') -ceq '"error"') { $kind = 'lmdeploy' }
    }
    if (-not $kind) {
      $kind = Get-InfName $base $status $hint $C.Other
      if (-not $kind) { return }
    }
  }
  if ($kind -ceq 'llama-server') {
    $ids = @($list.Pairs | Where-Object { $_[0] -ceq '.data[0].id' } | ForEach-Object { $_[1] }) -join "`n"
    if (($C.Name + $ids).Contains('llamafile') -or ($C.Name + $ids).Contains('"/zip/')) { $kind = 'llamafile' }
  }
  if ($kind -ceq 'lmstudio' -and $status -ceq 'up' -and ($g = Test-InfHas $base '/api/v0/models' '.data[0].id')) { $list = $g }
  $models = '[]'; $left = 0
  if ($status -ceq 'up') {
    $models, $left = Get-InfModels $list $(if ($kind -ceq 'ollama') { '.models' } else { '.data' }) $kind $ps
  }
  $ver = Get-InfStr $ver 120
  $sb = New-Object System.Text.StringBuilder
  [void]$sb.Append('{"port":').Append($C.Port).Append(',"bind":"').Append($C.Bind).Append('","kind":"').Append($kind).Append('"')
  if ($ver) { [void]$sb.Append(',"version":').Append($ver) }
  [void]$sb.Append(',"status":"').Append($status).Append('"')
  if ($C.Pid) {
    [void]$sb.Append(',"pid":').Append($C.Pid).Append(',"process":')
    Write-Json $sb $C.Name
  }
  [void]$sb.Append(',"models":').Append($models).Append('}')
  [pscustomobject]@{ Json = $sb.ToString(); Left = [int]$left }
}

# The report of the model runners on this machine, at most 20 with at most 200 models each, with
# its newline, as agent.sh --inference-print prints it. leftOut counts the runners and the models
# that were left out for that.
function Get-InferenceReport {
  $ports = $env:INFERENCE_PORTS
  if (-not $ports) { $ports = '11434 1234 8000 30000 9931 8080 5000 3000 1337 5001 9997 2242 23333 12434 13305' }
  $kept = New-Object System.Collections.Generic.List[string]
  $left = 0
  foreach ($c in @(Get-InfCandidates $ports)) {
    if (-not $c) { continue }
    $r = Get-InfRunner $c
    if (-not $r) { continue }
    if ($kept.Count -lt 20) { $kept.Add($r.Json); $left += $r.Left } else { $left++ }
  }
  '{"v":1,"runners":[' + ($kept -join ',') + '],"leftOut":' + $left + "}`n"
}

# One round: finds the runners and posts the report if the hub needs it, when it changed or the
# hub asked for it (Want), but never again one the hub refused, which only a change can fix.
# Returns what the main loop keeps of it.
function Invoke-InferenceRound([string]$Url, [string]$Key, [bool]$Want, [string]$Sent, [string]$Refused) {
  $out = @{ Sent = $Sent; Refused = $Refused; ClearWant = $false; Backoff = $false }
  $body = [Text.Encoding]::UTF8.GetBytes((Get-InferenceReport))
  $hash = Get-ReportHash $body
  if (($Want -or $hash -cne $Sent) -and $hash -cne $Refused) {
    $a = Invoke-AgentPost "$Url/api/agent/inference" $body 30000 $Key
    $text = [string]$a.Text
    if ($text.Length -gt 200) { $text = $text.Substring(0, 200) }
    if ($a.Failed) { Write-Log "inference: couldn't reach $Url" }
    elseif ($a.Status -ge 200 -and $a.Status -lt 300) { $out.Sent = $hash; $out.Refused = ''; $out.ClearWant = $true }
    elseif ($a.Status -eq 404) {
      if ($a.Text.Contains('on the tailnet')) { Write-Log "inference: HTTP 404: $text" }
      else {
        $out.Backoff = $true; $out.ClearWant = $true
        Write-Log "inference: this hub doesn't take reports, so the agent asks again in 10 minutes"
      }
    } elseif ($a.Status -eq 400) {
      # The hub keeps the report before, and would refuse this one each time.
      $out.Refused = $hash; $out.ClearWant = $true
      Write-Log "inference: HTTP 400, so the agent waits for the runners to change: $text"
    } elseif ($a.Status -eq 409) {
      # Finding is off; the next heartbeat says so.
      $out.ClearWant = $true
    } else { Write-Log "inference: HTTP $($a.Status): $text" }
  }
  [pscustomobject]$out
}

# Coding sessions and live threads use the same homes. The installed task runs as SYSTEM, so
# an administrator names the profiles to read. Never guess by walking every Windows account.
function Get-CodingRoots($Options) {
  foreach ($profileDir in $Options.Homes) {
    foreach ($tool in 'claude', 'codex') {
      $dir = [IO.Path]::Combine($profileDir, ".$tool")
      if ($profileDir -eq $HOME) {
        if ($tool -eq 'claude' -and $env:CLAUDE_CONFIG_DIR) { $dir = $env:CLAUDE_CONFIG_DIR }
        if ($tool -eq 'codex' -and $env:CODEX_HOME) { $dir = $env:CODEX_HOME }
      }
      if (-not [IO.Path]::IsPathRooted($dir) -or $dir.StartsWith('\\')) { continue }
      # A profile's owner can put a junction anywhere below it. Don't follow it as SYSTEM.
      $d = [IO.DirectoryInfo]::new($dir)
      while ($d -and $d.Exists -and -not ($d.Attributes -band [IO.FileAttributes]::ReparsePoint)) { $d = $d.Parent }
      if ($d) {
        if ($d.Exists -and -not $Options.Native.Warned) {
          Write-Log 'sessions: skipped a junction or symbolic link. Set BIELD_SESSION_HOMES to the physical profile directory.'
          $Options.Native.Warned = $true
        }
        continue
      }
      $sub = if ($tool -eq 'claude') { 'projects' } else { 'sessions' }
      $logs = [IO.DirectoryInfo]::new([IO.Path]::Combine($dir, $sub))
      if ($logs.Exists -and -not ($logs.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        if ($env:OS -eq 'Windows_NT') { Initialize-CodingFiles $Options.Native }
        @{ Tool = $tool; Dir = $dir; Logs = $logs }
      }
    }
  }
}

function Get-CodingFiles($Dir, [string]$Pattern, [switch]$Recurse) {
  try {
    $d = [IO.DirectoryInfo]::new([string]$Dir)
    if (-not $d.Exists -or ($d.Attributes -band [IO.FileAttributes]::ReparsePoint)) { return }
    foreach ($file in $d.GetFiles($Pattern)) {
      if (-not ($file.Attributes -band [IO.FileAttributes]::ReparsePoint)) { $file }
    }
    if ($Recurse) {
      foreach ($child in $d.GetDirectories()) { Get-CodingFiles $child.FullName $Pattern -Recurse }
    }
  } catch [IO.IOException] {} catch [UnauthorizedAccessException] {}
}

function Get-Project([string]$Path) {
  $name = ($Path.TrimEnd('/','\') -split '[/\\]')[-1]
  $name.Substring(0, [math]::Min(80, $name.Length))
}

function Get-CodingTime($Stamp) {
  if ($Stamp -is [datetime]) { return [datetimeoffset]$Stamp }
  [datetimeoffset]::Parse($Stamp, [Globalization.CultureInfo]::InvariantCulture)
}

# Transcripts normally only grow. Reset just this file on rotation or a rewrite.
function Test-CodingReset($File, $Cursor) {
  $Cursor.Created -ne $File.CreationTimeUtc -or $Cursor.Size -gt $File.Length -or
    ($Cursor.Size -eq $File.Length -and $Cursor.Modified -ne $File.LastWriteTimeUtc)
}

# Keep byte offsets only up to a complete newline. Read a bounded block at a time, even when
# a tool wrote a very long line. The bytes of a partial record stay on disk for the next read.
function Read-CodingLines($File, $Cursor, [string]$Filter, [scriptblock]$Read, [scriptblock]$Checkpoint, [switch]$First, $Json) {
  $Cursor.Modified = $File.LastWriteTimeUtc
  $Cursor.Size = $File.Length
  $saved = $Cursor.Offset
  $limit = if ($First) { [math]::Min([long]8MB, $File.Length) } else { $File.Length }
  if ($saved -ge $limit) { return }
  $stream = Open-CodingFile $File
  try {
    $stream.Position = $Cursor.Offset
    $buf = [byte[]]::new(65536)
    $line = [IO.MemoryStream]::new()
    $skip = $Cursor.SkipPartial
    while ($stream.Position -lt $limit) {
      $n = $stream.Read($buf, 0, [math]::Min([long]$buf.Length, $limit - $stream.Position))
      if (-not $n) { break }
      for ($i = 0; $i -lt $n; $i = $end + 1) {
        $end = [array]::IndexOf($buf, [byte]10, $i, $n - $i)
        if ($end -lt 0) { $end = $n }
        if ($line.Length + $end - $i -gt 8MB) { $skip = $true }
        if (-not $skip) { $line.Write($buf, $i, $end - $i) }
        if ($end -eq $n) { break }
        $Cursor.Offset = $stream.Position - $n + $end + 1
        if (-not $skip) {
          $text = [Text.Encoding]::UTF8.GetString($line.GetBuffer(), 0, [int]$line.Length)
          if ([regex]::IsMatch($text, $Filter)) {
            # A broken line must neither lose the next one nor end up in the log.
            try {
              if ($Json) { $record = $Json.DeserializeObject($text) }
              else { $record = ConvertFrom-Json -InputObject $text -ErrorAction Stop }
              if ($record) { & $Read $record }
            } catch {}
          }
        }
        if ($First) { return }
        if ($Checkpoint -and $Cursor.Offset - $saved -ge 16MB) {
          & $Checkpoint
          $saved = $Cursor.Offset
        }
        $skip = $Cursor.SkipPartial = $false
        $line.SetLength(0)
      }
    }
    # Once an oversize record is discarded, don't reread it while waiting for its newline.
    if ($skip) { $Cursor.Offset = $stream.Position; $Cursor.SkipPartial = $true }
    # Offset is where parsing resumes. Remember how far we actually read too, so an
    # unfinished line doesn't make every poll rebuild the report. A checkpoint saved
    # mid-scan must still resume even if the log hasn't grown since the interruption.
    $Cursor.ReadThrough = $stream.Position
    if ($Checkpoint -and $Cursor.Offset -gt $saved) { & $Checkpoint }
  } finally { $stream.Dispose() }
}

# As in SESS_AWK, a row holds the total for one session, model, speed and UTC hour.
# Always send the new total, so retrying a request or restarting the agent costs nothing twice.
function Add-SessionUsage($File, $At, $Model, $Speed, $Counts, [double]$Cost = 0) {
  $id = $File.Id
  if (-not $id -or $id.Length -gt 128 -or $id -match '\p{Cc}' -or
      -not $Model -or $Model.Length -gt 160 -or $Model -match '\p{Cc}' -or $Model -eq '<synthetic>') { return }
  $hour = $At.Substring(0, 13)
  if ($hour -lt $File.Cutoff -or $Cost -lt 0 -or $Cost -gt 1e6) { return }
  foreach ($v in $Counts) { if ($v -lt 0 -or $v -gt 1e13) { return } }
  $key = $File.Tool + [char]9 + $id
  $s = $File.Sessions[$key]
  if (-not $s) {
    $s = @{ tool = $File.Tool; id = $id; project = $File.Project; first = $At; last = $At }
    $File.Sessions[$key] = $s
  }
  if ($At -lt $s.first) { $s.first = $At }
  if ($At -gt $s.last) { $s.last = $At }
  if (-not $s.project) { $s.project = $File.Project }
  $key += [char]9 + [string]$Model + [char]9 + $Speed + [char]9 + $hour
  $u = $File.Usage[$key]
  if (-not $u) {
    $u = @{
      tool = $File.Tool; session = $id; model = $Model; speed = $Speed; hour = $hour
      in = 0L; cr = 0L; cw = 0L; out = 0L; reason = 0L; n = 0L; cost = [decimal]0
    }
    $File.Usage[$key] = $u
  }
  $u.in += $Counts[0]; $u.cr += $Counts[1]; $u.cw += $Counts[2]
  $u.out += $Counts[3]; $u.reason += $Counts[4]; $u.n++
  $u.cost += [math]::Round([decimal]$Cost, 6, [MidpointRounding]::AwayFromZero)
}

function Set-SessionLimit($File, $Tool, $Id, $At, $Window, $Used, $Resets, $Status, $Plan) {
  if ($Id -cnotmatch '^[A-Za-z0-9][A-Za-z0-9:_.-]{0,63}$' -or $Window -lt 0 -or
      $Window -gt 1000000 -or $Resets -lt 0 -or $Resets -gt 1099511627776) { return }
  $key = "$Tool/$Id"
  if ($File.Limits[$key].seen -gt $At) { return }
  $File.Limits[$key] = [ordered]@{
    tool = $Tool; id = $Id; window = [int]$Window; used = $Used
    resets = [long]$Resets; status = $Status; plan = [string]$Plan; seen = $At
  }
}

function Read-ClaudeUsage($File, $Row, $At, $Seen) {
  $m = $Row.message
  if ($Row.type -ne 'assistant' -or -not $m) { return }
  $q = $Row.quotaLimits
  if ($q.status -eq 'rejected' -and $q.rateLimitType) {
    $window = switch ($q.rateLimitType) { five_hour { 300 } seven_day { 10080 } default { 0 } }
    Set-SessionLimit $File claude $q.rateLimitType $At $window $null $q.resetsAt rejected ''
  }
  if (-not $m.usage -or -not $m.model -or $m.model -eq '<synthetic>' -or -not $Row.sessionId) { return }
  # A response repeats on several lines and may also be copied into a fork or sub-agent.
  $key = [string]$m.id + ':' + $Row.requestId
  if ($key -ne ':') {
    if (-not $Seen.Add($key)) { return }
    [void]$File.Responses.Add($key)
  }
  $File.Id = [string]$Row.sessionId
  $File.Project = Get-Project $Row.cwd
  $speed = if ($m.usage.speed -eq 'fast') { 'fast' } else { 'standard' }
  $model = [string]$m.model
  $cost = [double]$Row.costUSD
  foreach ($part in @($m.usage) + @($m.usage.iterations)) {
    if (-not $part) { continue }
    if ($part -ne $m.usage) {
      if ($part.type -ne 'advisor_message') { continue }
      $model = [string]$part.model
      $cost = 0
    }
    $counts = [long[]]@($part.input_tokens, $part.cache_read_input_tokens, $part.cache_creation_input_tokens, $part.output_tokens, 0)
    Add-SessionUsage $File $At $model $speed $counts $cost
  }
}

# Input includes both cache counters, and output includes reasoning. Keep all six for comparing
# snapshots, then take the cached part out of input only when adding the request to the report.
function Test-CodexCounts($A) {
  foreach ($n in $A) { if ($n -lt 0 -or $n -gt 1e13) { return $false } }
  $A[1] + $A[2] -le $A[0] -and $A[4] -le $A[3] -and $A[5] -ge $A[0] + $A[3]
}

function Get-CodexCounts($Usage) {
  if ($null -eq $Usage.input_tokens -or $null -eq $Usage.output_tokens) { return }
  $a = [long[]]@($Usage.input_tokens, $Usage.cached_input_tokens, $Usage.cache_write_input_tokens,
    $Usage.output_tokens, $Usage.reasoning_output_tokens, $Usage.total_tokens)
  if ($null -eq $Usage.total_tokens) { $a[5] = $a[0] + $a[3] }
  if (Test-CodexCounts $a) { return ,$a }
}

function Add-CodexUsage($File, $Record, $A) {
  if ($A[0] + $A[3] -eq 0) { return }
  $counts = @(($A[0] - $A[1] - $A[2]), $A[1], $A[2], $A[3], $A[4])
  Add-SessionUsage $File $Record.At $Record.Model $Record.Speed $counts
}

# An interrupted request can be missing from the snapshots. Count the intervening records only
# when they explain the gap exactly, less the last request which the snapshot already includes.
function Add-CodexGap($File, $Pending, $Delta, $Last) {
  if (-not $Pending.Count) { return $false }
  $rest = $Pending[-1].Counts.Clone()
  for ($i = 0; $i -lt 6; $i++) {
    $sum = 0L
    foreach ($r in $Pending) { $sum += $r.Counts[$i] }
    if ($sum -ne $Delta[$i]) { return $false }
    $rest[$i] -= $Last[$i]
  }
  if (-not (Test-CodexCounts $rest)) { return $false }
  $Pending[-1].Counts = $rest
  foreach ($r in $Pending) { Add-CodexUsage $File $r $r.Counts }
  $true
}

function Read-CodexUsage($File, $Row, $At, $Stamp) {
  $p = $Row.payload
  if ($Row.type -eq 'session_meta') {
    if ($File.Meta) { return }
    $File.Meta = $true
    if ($p.id) { $File.Id = [string]$p.id } elseif ($p.session_id) { $File.Id = [string]$p.session_id }
    $File.Project = Get-Project $p.cwd
    if ($p.forked_from_id -or $p.parent_thread_id) { $File.Anchor = $Stamp.UtcTicks }
    return
  }
  if ($Row.type -eq 'turn_context') {
    if ($p.model) { $File.Model = [string]$p.model }
    return
  }
  if ($p.type -eq 'thread_settings_applied') {
    $File.Speed = switch ($p.thread_settings.service_tier) {
      { $_ -in 'priority','fast' } { 'fast' } ultrafast { 'ultrafast' } default { 'standard' }
    }
    return
  }
  $record = @{ At = $At; Model = $File.Model; Speed = $File.Speed }
  if ($p.type -eq 'token_count') {
    $limits = $p.rate_limits
    foreach ($kind in 'primary','secondary') {
      $w = $limits.$kind
      if ($limits.limit_id -and $w.window_minutes -gt 0) {
        $used = [math]::Round([double]$w.used_percent, 2)
        Set-SessionLimit $File codex ($limits.limit_id + ':' + $kind) $At $w.window_minutes $used $w.resets_at ok $limits.plan_type
      }
    }
    if (-not $File.Model -or (-not $p.info.last_token_usage -and -not $p.info.total_token_usage)) { return }
  } elseif ($Row.type -eq 'token_usage_record' -and $File.Model) {
    $record.Counts = Get-CodexCounts $p.usage
    if (-not $record.Counts) { return }
  } else { return }

  # The burst of history at the start of a fork gives it a baseline, never a charge.
  $copy = $File.Anchor -and ($Stamp.UtcTicks - $File.Anchor) -lt [timespan]::TicksPerSecond
  if ($copy) { $File.Anchor = $Stamp.UtcTicks }
  elseif ($File.Anchor) { $File.Anchor = $null; $File.Signature = '' }
  if ($record.Counts) {
    if (-not $copy -and $File.Pending.Count -lt 4096) { [void]$File.Pending.Add($record) }
    return
  }
  $last = Get-CodexCounts $p.info.last_token_usage
  $total = Get-CodexCounts $p.info.total_token_usage
  $prev = $File.Prev
  $pending = $File.Pending
  if ($total) {
    $File.Prev = $total
    $File.Pending = [Collections.Generic.List[object]]::new()
    if ($total[0] + $total[3] -eq 0) { $File.Sequence = '' }
  } elseif ($p.info.total_token_usage) { return }
  if (-not $last) { return }
  $sig = $last -join ' '
  if ($total -and $copy) { $File.Signature = $sig; return }
  if ($last[0] + $last[3] -eq 0) { $File.Signature = ''; return }
  if ($last[5] -ne $last[0] + $last[3]) { return }
  if ($total) {
    $delta = $total.Clone()
    if ($prev) {
      for ($i = 0; $i -lt 6; $i++) { $delta[$i] -= $prev[$i] }
      if (($total -join ' ') -eq ($prev -join ' ')) { return }
    }
    if (($total -join ' ') -eq $sig) {
      $seq = "$($Stamp.UtcTicks) $sig"
      if ($File.Sequence -eq $seq) { $File.Prev = $prev; return }
      $File.Sequence = $seq
    } elseif (-not $prev) {
      for ($i = 0; $i -lt 6; $i++) { $delta[$i] -= $last[$i] }
      if (-not (Test-CodexCounts $delta)) { return }
    } elseif (($delta -join ' ') -ne $sig -and -not (Add-CodexGap $File $pending $delta $last)) { return }
  } else {
    if ($sig -eq $File.Signature) { return }
    $File.Prev = $last.Clone()
    if ($prev) { for ($i = 0; $i -lt 6; $i++) { $File.Prev[$i] += $prev[$i] } }
  }
  $File.Signature = $sig
  if (-not $copy) { Add-CodexUsage $File $record $last }
}

# The installer protects the folder holding env. Only the installed loop (or a loop with
# an explicit settings file) checkpoints there. Print modes never write anything.
function Clear-SessionFiles($Disk, $Keep) {
  if (-not $Disk.Dir -or -not [IO.Directory]::Exists($Disk.Dir)) { return }
  foreach ($f in Get-CodingFiles $Disk.Dir '*') {
    if ($f.Name -match '^[a-f0-9]{64}\.xml(\.new)?$' -and -not $Keep.ContainsKey($f.Name)) {
      try { [IO.File]::Delete($f.FullName) } catch { Write-Log 'sessions: could not remove a checkpoint' }
    }
  }
}

# The file contains counters, response IDs, project basenames and parser state. Never keep
# the lines themselves.
function Save-SessionFile($Disk, $Name, $State) {
  if (-not $Disk.Dir) { return }
  $path = [IO.Path]::Combine($Disk.Dir, $Name)
  try {
    $xml = [Management.Automation.PSSerializer]::Serialize($State, 10)
    [void][IO.Directory]::CreateDirectory($Disk.Dir)
    [IO.File]::WriteAllText("$path.new", $xml)
    if ([IO.File]::Exists($path)) { [IO.File]::Replace("$path.new", $path, [NullString]::Value) }
    else { [IO.File]::Move("$path.new", $path) }
  } catch {
    if (-not $Disk.Warned) { Write-Log "sessions: couldn't save progress ($($_.Exception.GetType().Name))"; $Disk.Warned = $true }
  }
}

function New-SessionFile($Entry) {
  $f = $Entry.Info
  @{
    Tool = $Entry.Tool; Id = $f.BaseName -replace '^.*(.{36})$', '$1'; Speed = 'standard'
    Pending = [Collections.ArrayList]::new(); Offset = 0L; Created = $f.CreationTimeUtc
    Responses = [Collections.Generic.List[string]]::new(); Limits = @{}
    Sessions = [hashtable]::new([StringComparer]::Ordinal); Usage = [hashtable]::new([StringComparer]::Ordinal)
  }
}

# A file can share a session with another file, as a Claude sub-agent does. Fold just the
# contributions in the current window. Discarding one cursor never discards another's rows.
function Merge-SessionFiles($States, $Tools, $Cutoff) {
  $sessions = [hashtable]::new([StringComparer]::Ordinal)
  $usage = [hashtable]::new([StringComparer]::Ordinal)
  $limits = @{}
  foreach ($part in $States) {
    foreach ($kv in $part.Sessions.GetEnumerator()) {
      $s = $kv.Value
      if ($s.last -lt $Cutoff) { continue }
      $old = $sessions[$kv.Key]
      if (-not $old) { $sessions[$kv.Key] = $s.Clone(); continue }
      if ($s.first -lt $old.first) { $old.first = $s.first }
      if ($s.last -gt $old.last) { $old.last = $s.last }
      if (-not $old.project) { $old.project = $s.project }
    }
    foreach ($kv in $part.Usage.GetEnumerator()) {
      $u = $kv.Value
      if ($u.hour -lt $Cutoff) { continue }
      $old = $usage[$kv.Key]
      if (-not $old) { $usage[$kv.Key] = $u.Clone(); continue }
      foreach ($k in 'in','cr','cw','out','reason','n','cost') { $old[$k] += $u[$k] }
    }
    foreach ($kv in $part.Limits.GetEnumerator()) {
      if ($kv.Value.seen -ge $limits[$kv.Key].seen) { $limits[$kv.Key] = $kv.Value }
    }
  }
  [ordered]@{
    v = 1; tools = @($Tools.Values | Sort-Object { $_.tool })
    sessions = @($sessions.Values | Sort-Object { $_.tool }, { $_.id })
    usage = @($usage.Values | Sort-Object { $_.tool }, { $_.session }, { $_.model }, { $_.speed }, { $_.hour })
    limits = @($limits.Values | Sort-Object { $_.tool }, { $_.id })
  }
}

function Get-SessionReport($Options, $Cache, $Progress) {
  $cut = [datetime]::UtcNow.AddDays(-$Options.SESSIONS_DAYS)
  $cutoff = $cut.ToString('yyyy-MM-ddTHH')
  $tools = @{}
  $disk = $Options.Disk
  $states = @{}
  $seen = [Collections.Generic.HashSet[string]]::new()
  $files = foreach ($root in Get-CodingRoots $Options) {
    $tools[$root.Tool] = [ordered]@{ tool = $root.Tool; status = 'ok' }
    foreach ($f in Get-CodingFiles $root.Logs.FullName '*.jsonl' -Recurse) {
      # NTFS directory entries can lag behind an open writer. Refresh before
      # checking the cutoff or deciding that the reader has caught up.
      $f.Refresh()
      if ($f.LastWriteTimeUtc -lt $cut) { continue }
      $name = (Get-ReportHash ([Text.Encoding]::UTF8.GetBytes("$($Options.SESSIONS_DAYS)/$($root.Tool)/$($f.FullName)"))) + '.xml'
      if ($states.ContainsKey($name)) { continue }
      $old = $null
      if ($Cache.Files) { $old = $Cache.Files[$name] }
      if (-not $old -and $disk.Dir) {
        $path = [IO.Path]::Combine($disk.Dir, $name)
        if ([IO.File]::Exists($path)) {
          try { $old = [Management.Automation.PSSerializer]::Deserialize([IO.File]::ReadAllText($path)) }
          catch { $old = $null }
        }
      }
      $entry = @{ Info = $f; Tool = $root.Tool; Name = $name; Sub = $f.FullName -match '[/\\]subagents[/\\]' }
      if (-not $old -or $old.Tool -ne $root.Tool -or $old.Usage -isnot [hashtable] -or
          $old.Offset -lt 0 -or $old.Offset -gt $old.Size -or (Test-CodingReset $f $old)) {
        $old = New-SessionFile $entry
      }
      foreach ($response in $old.Responses) { [void]$seen.Add($response) }
      $states[$name] = $old
      if ($old.Offset -lt $f.Length -and $old.ReadThrough -ne $f.Length) { $entry }
    }
  }
  if ($Progress -and -not $tools.Count -and -not $Cache.Warned) {
    Write-Log 'sessions: no local Claude Code or Codex logs found. Check BIELD_SESSION_HOMES in the agent settings. The scheduled task runs as SYSTEM.'
    $Cache.Warned = $true
  }
  # With no changes, there's no need to sort or serialize a large history again.
  if (-not $files -and -not $Cache.Retry -and $null -ne $Cache.Sent -and $Cache.Cutoff -eq $cutoff -and
      $Cache.Files.Count -eq $states.Count -and $Cache.Tools -eq ($tools.Keys -join ',')) { return }
  $Cache.Retry = $true
  $Cache.Cutoff = $cutoff
  $Cache.Tools = $tools.Keys -join ','
  $Cache.Files = $states
  Clear-SessionFiles $disk $states
  # Windows PowerShell can read the same records as dictionaries without building a
  # PSObject for every nested field. Load the framework assembly once per reader.
  # PowerShell 7 and machines without it keep using ConvertFrom-Json.
  if ($files -and $PSVersionTable.PSEdition -eq 'Desktop' -and -not $Cache.ContainsKey('Json')) {
    $Cache.Json = Read-Value {
      Add-Type -AssemblyName System.Web.Extensions -ErrorAction Stop
      $json = [System.Web.Script.Serialization.JavaScriptSerializer]::new()
      $json.MaxJsonLength = 8MB
      $json
    }
  }
  $timer = [Diagnostics.Stopwatch]::StartNew()
  # Codex rollouts are independent. Claude copies responses on resume, so read the originals
  # before the copies, just as the shell agent does. Sub-agents come last.
  $order = { if ($_.Tool -eq 'codex') { -$_.Info.LastWriteTimeUtc.Ticks } else { $_.Info.LastWriteTimeUtc.Ticks } }
  foreach ($entry in ($files | Sort-Object { $_.Sub }, $order)) {
    $f = $entry.Info
    $state = $states[$entry.Name]
    $state.Cutoff = $cutoff
    $filter = if ($state.Tool -eq 'claude') { '"(usage|quotaLimits)"\s*:' }
              else { '^.{0,240}"(session_meta|turn_context|token_count|token_usage_record|thread_settings_applied)"' }
    try {
      Read-CodingLines $f $state $filter {
        param($row)
        if (-not $row.timestamp) { return }
        $stamp = Get-CodingTime $row.timestamp
        $at = $stamp.UtcDateTime.ToString('yyyy-MM-ddTHH:mm:ssZ')
        if ($state.Tool -eq 'claude') { Read-ClaudeUsage $state $row $at $seen }
        else { Read-CodexUsage $state $row $at $stamp }
      } {
        Save-SessionFile $disk $entry.Name $state
        if ($Progress -and $timer.Elapsed.TotalSeconds -ge 15) {
          & $Progress (Merge-SessionFiles $states.Values $tools $cutoff)
          $timer.Restart()
        }
      } -Json $Cache.Json
    } catch { $tools[$state.Tool].status = 'unreadable' }
  }
  Merge-SessionFiles $states.Values $tools $cutoff
}

# A Codex server can hold many sessions. Ask Windows which process has each writer lock open,
# as agent.sh asks /proc/locks. A leftover file or a running desktop alone proves nothing.
function Initialize-CodingFiles($Native) {
  # Threads and usage start together. Compile once, even if policy blocks Add-Type.
  [Threading.Monitor]::Enter($Native)
  try {
    if ($Native.Tried -or ('BieldFile' -as [type])) { return }
    $Native.Tried = $true
    Add-Type -ErrorAction Stop -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;
public static class BieldFile {
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    static extern uint GetFinalPathNameByHandle(SafeFileHandle file, System.Text.StringBuilder name, uint size, uint flags);

    public static bool Matches(SafeFileHandle file, string path) {
        var name = new System.Text.StringBuilder(path.Length + 5);
        uint n = GetFinalPathNameByHandle(file, name, (uint)name.Capacity, 0);
        return n > 0 && n < name.Capacity &&
            String.Equals(name.ToString(), @"\\?\" + path, StringComparison.OrdinalIgnoreCase);
    }

    [DllImport("ntdll.dll")]
    static extern int NtQueryInformationFile(SafeFileHandle file, [Out] IntPtr[] status,
        [Out] IntPtr[] info, int size, int kind);

    public static int[] Holders(SafeFileHandle file) {
        // FileProcessIdsUsingFileInformation (47) returns a ULONG count, then aligned ULONG_PTRs.
        var info = new IntPtr[64];
        if (NtQueryInformationFile(file, new IntPtr[2], info, info.Length * IntPtr.Size, 47) != 0)
            return new int[0];
        int count = (int)(info[0].ToInt64() & 0xffffffff);
        if (count < 0 || count >= info.Length) return new int[0];
        var ids = new int[count];
        for (int i = 0; i < count; i++) ids[i] = info[i+1].ToInt32();
        return ids;
    }
}
"@
  } catch {
    Write-Log "sessions: cannot verify open files ($($_.Exception.GetBaseException().GetType().Name)). Check the Add-Type policy."
  } finally { [Threading.Monitor]::Exit($Native) }
}

# A directory can change to a junction after enumeration. Check the handle we will read.
function Open-CodingFile($File) {
  $stream = [IO.File]::Open($File.FullName, 'Open', 'Read', 'ReadWrite, Delete')
  try {
    if ($env:OS -eq 'Windows_NT' -and -not [BieldFile]::Matches($stream.SafeFileHandle, $File.FullName)) {
      if (-not $script:WarnedCodingPath) {
        Write-Log 'sessions: skipped a file whose open path differs. Use the full physical path in BIELD_SESSION_HOMES, without short names or drive aliases.'
        $script:WarnedCodingPath = $true
      }
      throw 'unexpected path'
    }
    $stream
  } catch { $stream.Dispose(); throw }
}

function Get-CodexHolder($Lock) {
  $stream = Open-CodingFile $Lock
  try { [BieldFile]::Holders($stream.SafeFileHandle) } finally { $stream.Dispose() }
}

function Get-ThreadProcesses {
  foreach ($p in Get-Process -Name claude,codex,node -ErrorAction SilentlyContinue) {
    try { @{ Tool = $p.ProcessName.ToLowerInvariant(); Id = $p.Id; Start = [string]$p.StartTime.ToFileTimeUtc() } } catch {}
  }
}

function Read-ThreadEvent($T, $Row) {
  $p = $Row.payload
  if ($T.Tool -eq 'codex') {
    if ($Row.type -eq 'session_meta' -and -not $T.Meta) {
      $T.Meta = $true
      $T.Sub = $p.parent_thread_id -or $null -ne $p.source.subagent -or ($p.id -and $p.id -ne $T.Id)
      $T.Project = Get-Project $p.cwd
      $T.Started = (Get-CodingTime $Row.timestamp).ToUnixTimeSeconds()
    }
    switch ($p.type) {
      task_started { $T.State = 'working' }
      { $_ -in 'task_complete','turn_aborted' } { $T.State = 'idle'; $T.Open.Clear() }
      { $_ -in 'function_call','custom_tool_call' } { if ($p.call_id) { $T.Open[$p.call_id] = $p.name } }
      { $_ -in 'function_call_output','custom_tool_call_output' } { if ($p.call_id) { $T.Open.Remove($p.call_id) } }
    }
    return
  }
  if ($Row.type -eq 'custom-title') { $T.Title = $Row.customTitle; return }
  if ($Row.isSidechain -or $Row.isMeta) { return }
  $m = $Row.message
  if ($m.role -eq 'assistant') {
    $T.State = if ($m.stop_reason -and $m.stop_reason -ne 'tool_use') { 'idle' } else { '' }
    foreach ($item in $m.content) {
      if ($item.type -eq 'tool_use' -and $item.id) { $T.Open[$item.id] = $item.name; $T.Last = $item.id }
    }
  } elseif ($m.role -eq 'user') {
    $T.State = 'working'
    foreach ($item in $m.content) { if ($item.tool_use_id) { $T.Open.Remove($item.tool_use_id) } }
  }
}

function Get-ThreadState($T, $Status, $Activity) {
  if ($T.Tool -eq 'claude') {
    if ($T.Last -and $T.Open[$T.Last] -in 'AskUserQuestion','ExitPlanMode') { return 'waiting' }
    if ($Status -eq 'busy') { return 'working' }
    if ($Status -eq 'idle') { return 'idle' }
  } elseif ($T.Open.Values -contains 'request_user_input') { return 'waiting' }
  if ($T.Open.Count) { return 'working' }
  if ($T.State) { return $T.State }
  if ([datetimeoffset]::UtcNow.ToUnixTimeSeconds() - $Activity -lt 30) { return 'working' }
  'idle'
}

function Get-ThreadReport($Options, $Cache) {
  $procs = @{}
  foreach ($proc in Get-ThreadProcesses) { $procs[$proc.Id] = $proc }
  $live = @{}
  $items = foreach ($root in Get-CodingRoots $Options) {
    $owners = @{}
    $names = @{}
    $tool = $root.Tool
    if ($tool -eq 'claude') {
      foreach ($f in Get-CodingFiles "$($root.Dir)/sessions" '*.json') {
        if ($f.Length -gt 1MB) { continue }
        try {
          $stream = Open-CodingFile $f
          try {
            if ($stream.Length -gt 1MB) { continue }
            $s = ConvertFrom-Json -InputObject ([IO.StreamReader]::new($stream).ReadToEnd())
          } finally { $stream.Dispose() }
          $proc = $procs[[int]$s.pid]
          if (-not $proc -or ($s.procStart -and $proc.Start -ne [string]$s.procStart)) { continue }
          if ($proc.Tool -eq 'node' -and $s.procStart) {
            # npm starts Node. Match its script argument locally, never report the command.
            $p = Get-CimInstance Win32_Process -Filter "ProcessId=$($proc.Id)" -Property CommandLine
            if ($p.CommandLine -notmatch '^(?:"[^"]+"|\S+)\s+(?:"[^"]+|[^\s"]+)[\\/]@anthropic-ai[\\/]claude-code[\\/]cli\.js"?(?:\s|$)') { continue }
          } elseif ($proc.Tool -ne $tool) { continue }
          $owners[$s.sessionId] = @{ Process = $proc; Session = $s }
        } catch {}
      }
      $filter = '"(custom-title|assistant|user)"'
    } else {
      foreach ($lock in Get-CodingFiles "$($root.Dir)/thread-writer-locks" '*.lock') {
        if ($lock.BaseName -notmatch '^[a-z0-9-]+$') { continue }
        try {
          foreach ($n in Get-CodexHolder $lock) {
            if ($procs[$n].Tool -eq $tool) { $owners[$lock.BaseName] = @{ Process = $procs[$n] } }
          }
        } catch {}
      }
      if (-not $owners.Count) { continue }
      # Keep titles only for open threads. A new writer might have a title earlier
      # in the index, so start over if the set of writers changes.
      foreach ($index in Get-CodingFiles $root.Dir 'session_index.jsonl') {
        $index.Refresh()
        if (-not $index.Exists) { continue }
        $writers = ($owners.Keys | Sort-Object) -join ','
        $cursor = $Cache[$index.FullName]
        if (-not $cursor -or $cursor.Writers -ne $writers -or (Test-CodingReset $index $cursor)) {
          $cursor = @{ Offset = 0L; Created = $index.CreationTimeUtc; Writers = $writers; Names = @{} }
        }
        $names = $cursor.Names
        Read-CodingLines $index $cursor '"thread_name"' {
          param($r)
          if ($r.id -and $owners[$r.id]) { $names[$r.id] = [string]$r.thread_name }
        }
        $live[$index.FullName] = $cursor
      }
      $filter = '^.{0,240}"(session_meta|task_started|task_complete|turn_aborted|(function_call|custom_tool_call)(_output)?)"'
    }
    if (-not $owners.Count) { continue }
    foreach ($log in Get-CodingFiles $root.Logs.FullName '*.jsonl' -Recurse) {
      $id = $log.BaseName
      if ($tool -eq 'codex') { $id = $id -replace '^rollout-.*-(.{36})$', '$1' }
      $owner = $owners[$id]
      if (-not $owner -or $id -notmatch '^[a-z0-9_.-]{1,128}$' -or $live["$tool/$id"]) { continue }
      $log.Refresh()
      if (-not $log.Exists) { continue }
      $proc = $owner.Process
      $session = $owner.Session
      $t = $Cache["$tool/$id"]
      if (-not $t -or (Test-CodingReset $log $t)) {
        $t = @{ Tool = $tool; Id = $id; Offset = 0L; Open = @{}; Created = $log.CreationTimeUtc }
      }
      try {
        # The first Codex record identifies sub-agents. Get current activity from the
        # tail without replaying an entire conversation when a writer first appears.
        $event = { param($r) Read-ThreadEvent $t $r }
        if ($log.Length - $t.Offset -gt 512KB) {
          if ($tool -eq 'codex' -and -not $t.Meta) { Read-CodingLines $log $t $filter $event -First }
          if ($log.Length - $t.Offset -gt 512KB) {
            $t.Offset = $log.Length - 512KB
            $t.SkipPartial = $true
            $t.Open.Clear()
            $t.State = ''
          }
        }
        Read-CodingLines $log $t $filter $event
        $live["$tool/$id"] = $t
        if ($t.Sub -or ($tool -eq 'codex' -and -not $t.Meta)) { continue }
        $at = ([datetimeoffset]$log.LastWriteTimeUtc).ToUnixTimeSeconds()
        $state = Get-ThreadState $t $session.status $at
        if ($session) {
          $t.Project = Get-Project $session.cwd
          $t.Started = [math]::Floor($session.startedAt / 1000)
          $at = [math]::Max($at, [long][math]::Floor($session.updatedAt / 1000))
          $title = if ($t.Title) { $t.Title } else { $session.name }
        } else { $title = $names[$id] }
        if (-not $title) {
          $title = $id.Substring(0, [math]::Min(8, $id.Length))
          if ($t.Project) { $title = $t.Project + ' ' + [char]183 + ' ' + $title }
        }
        [ordered]@{
          id = $id; tool = $tool; state = $state; title = $title.Substring(0, [math]::Min(120, $title.Length))
          project = $t.Project; startedAt = [long]$t.Started; lastActivityAt = $at
          pid = $proc.Id; pidStart = $proc.Start; tmux = ''
        }
      } catch {}
    }
  }
  $Cache.Clear()
  foreach ($key in $live.Keys) { $Cache[$key] = $live[$key] }
  $sorted = @($items | Sort-Object { $_.lastActivityAt }, { $_.id } -Descending)
  [ordered]@{ v = 1; threads = @($sorted | Select-Object -First 100); leftOut = [math]::Max(0, $sorted.Count - 100) }
}

function Get-ReportHash([byte[]]$Body) {
  $sha = [Security.Cryptography.SHA256]::Create()
  try { [BitConverter]::ToString($sha.ComputeHash($Body)).Replace('-', '').ToLowerInvariant() }
  finally { $sha.Dispose() }
}

# ConvertTo-Json keeps the six places of a reported cost. Use Write-Json for the ASCII print
# modes as on the heartbeat, since the console's code page need not be UTF-8.
function Send-CodingReport($Name, $Report, $Url, $Key, $Result) {
  $json = ConvertTo-Json -InputObject $Report -Compress -Depth 8
  $body = [Text.Encoding]::UTF8.GetBytes($json)
  $a = Invoke-AgentPost "$Url/api/agent/$Name" $body 30000 $Key
  if (-not $a.Failed -and $a.Status -ge 200 -and $a.Status -lt 300) {
    if ($Name -eq 'threads') { $Result.Sent = Get-ReportHash $body }
    return $true
  }
  if ($a.Status -eq 400 -or ($a.Status -eq 404 -and $a.Text -notlike '*on the tailnet*')) { $Result.Backoff = $true }
  Write-Log ("{0}: report failed (HTTP {1})" -f $Name, $a.Status)
  $false
}

function Invoke-SessionRound($Url, $Key, $Options, $Cache) {
  $result = @{}
  $progress = {
    param($snapshot)
    if (-not $result.Failed) {
      $result.Failed = -not (Send-SessionChanges $Url $Key $Cache $snapshot $result)
    }
  }
  $report = Get-SessionReport $Options $Cache $progress
  if ($report) { & $progress $report }
  $Cache.Retry = $result.Failed
  $result
}

function Send-SessionChanges($Url, $Key, $Cache, $Report, $Result) {
  # The key is the whole row. Only changed totals travel. Remember them only after every
  # chunk succeeds, so a lost answer anywhere in the round retries the same totals.
  $seen = [Collections.Generic.HashSet[string]]::new()
  $rows = @{}
  foreach ($kind in 'sessions','usage') {
    $rows[$kind] = @(foreach ($row in $report[$kind]) {
      $line = ConvertTo-Json -InputObject $row -Compress
      [void]$seen.Add($line)
      if (-not $Cache.Sent -or -not $Cache.Sent.Contains($line)) { $row }
    })
  }
  $info = ConvertTo-Json -InputObject @($report.tools, $report.limits) -Depth 5 -Compress
  $chunk = [ordered]@{ v = 1; tools = @(); sessions = @(); usage = @(); limits = @() }
  if ($Cache.Info -cne $info) { $chunk.tools = $report.tools; $chunk.limits = $report.limits }
  $n = [math]::Max($rows.sessions.Count, $rows.usage.Count)
  for ($i = 0; $i -lt $n -or ($i -eq 0 -and ($chunk.tools.Count -or $chunk.limits.Count)); $i += 400) {
    foreach ($kind in 'sessions','usage') {
      $last = [math]::Min($i + 399, $rows[$kind].Count - 1)
      $chunk[$kind] = @()
      if ($i -le $last) { $chunk[$kind] = @($rows[$kind][$i..$last]) }
    }
    if (-not (Send-CodingReport sessions $chunk $Url $Key $result)) { return $false }
    $chunk.tools = @(); $chunk.limits = @()
  }
  $Cache.Info = $info
  $Cache.Sent = $seen
  $true
}

function Invoke-ThreadRound($Url, $Key, $Options, $Cache, $Want, $Sent) {
  if (-not $Cache.Live) { $Cache.Live = @{} }
  $report = Get-ThreadReport $Options $Cache.Live
  $result = @{ Sent = $Sent }
  # Only the state and activity time change on most rounds. They fit on the heartbeat.
  $list = @(foreach ($t in $report.threads) {
    [ordered]@{ id = $t.id; tool = $t.tool; s = $t.state; at = $t.lastActivityAt }
  })
  $fixed = @(foreach ($t in $report.threads) {
    ConvertTo-Json -InputObject @($t.tool, $t.id, $t.title, $t.project, $t.startedAt, $t.pid, $t.pidStart) -Compress
  })
  $identity = [string]$report.leftOut + ':' + (($fixed | Sort-Object) -join ',')
  if ($Want -or $identity -cne $Cache.Identity) {
    if (Send-CodingReport threads $report $Url $Key $result) {
      $Cache.Identity = $identity
      $result.ClearWant = $true
    }
  }
  $result.Beat = [ordered]@{ v = 1; hash = [string]$result.Sent; list = $list }
  $result
}

function Receive-AgentRound($Reader) {
  # ToArray, as @() of an empty List[object] fails in PowerShell 7.
  foreach ($s in $Reader.Stopping.ToArray()) {
    if ($s.Handle.IsCompleted) { $s.PS.Dispose(); if ($s.Runspace) { $s.Runspace.Dispose() }; [void]$Reader.Stopping.Remove($s) }
  }
  $j = $Reader.Job
  if (-not $j -or -not $j.Handle.IsCompleted) { return }
  $Reader.Job = $null
  $r = $null
  try { $r = @($j.PS.EndInvoke($j.Handle))[-1] } catch {
    Write-Log "$($Reader.Name) round failed ($($_.Exception.GetBaseException().GetType().Name))"
  }
  $j.PS.Dispose()
  if (-not $r) { return }
  $Reader.Sent = [string]$r.Sent
  $Reader.Refused = [string]$r.Refused
  if ($r.ClearWant) { $Reader.Want = $false }
  if ($r.Backoff) { $Reader.Backoff = (Get-Date).AddSeconds(600); $Reader.Beat = $null }
  elseif ($Reader.Name -eq 'inference') { $Reader.Beat = $Reader.Sent }
  else { $Reader.Beat = $r.Beat }
}

# Turning a reader off cancels the round and forgets what it saw. The worker being stopped
# keeps its own cache until it exits, even if the hub turns the reader back on straight away.
function Start-AgentRound($Reader, $Seconds) {
  # Don't let a cancelled worker race a new checkpoint or its removal.
  if ($Reader.Name -eq 'sessions' -and $Reader.Stopping.Count) { return }
  if ($Reader.ClearDisk -and -not $Reader.Job) {
    Clear-SessionFiles $Settings.Disk @{}
    $Reader.ClearDisk = $false
  }
  if (-not $Reader.On) {
    if ($Reader.Job) {
      [void]$Reader.Job.PS.BeginStop($null, $null)
      $Reader.Job.Runspace = $Reader.Runspace
      $Reader.Stopping.Add($Reader.Job)
    } elseif ($Reader.Runspace) { $Reader.Runspace.Dispose() }
    if ($Reader.Runspace) {
      $fresh = New-AgentReader $Reader.Name
      $fresh.Stopping = $Reader.Stopping
      $fresh.ClearDisk = $Reader.ClearDisk
      $fresh.Cleared = $Reader.Cleared
      foreach ($k in $fresh.Keys) { $Reader[$k] = $fresh[$k] }
    }
    return
  }
  $now = Get-Date
  if ($now -lt $Reader.Next -or $now -lt $Reader.Backoff -or $Reader.Job) { return }
  $Reader.Next = $now.AddSeconds($Seconds)
  if (-not $Reader.Runspace) { $Reader.Runspace = New-AgentRunspace }
  $ps = [powershell]::Create()
  $ps.Runspace = $Reader.Runspace
  $arguments = @($ServerUrl, $Secret)
  switch ($Reader.Name) {
    inference { $call = 'Invoke-InferenceRound'; $arguments += @($Reader.Want, $Reader.Sent, $Reader.Refused) }
    sessions { $call = 'Invoke-SessionRound'; $arguments += @($Settings, $Reader.Cache) }
    threads { $call = 'Invoke-ThreadRound'; $arguments += @($Settings, $Reader.Cache, $Reader.Want, $Reader.Sent) }
  }
  $low = 'try { [Threading.Thread]::CurrentThread.Priority = [Threading.ThreadPriority]::BelowNormal } catch { }; '
  [void]$ps.AddScript('$ErrorActionPreference = ''Stop''; ' + $low + $call + ' @args')
  foreach ($x in $arguments) { [void]$ps.AddArgument($x) }
  $Reader.Job = @{ PS = $ps; Handle = $ps.BeginInvoke(); Runspace = $null }
}

if ($Mode -eq 'print') {
  [Console]::Out.WriteLine((Get-Payload))
  exit 0
}

if ($Mode -eq 'inference-print') {
  [Console]::Out.Write((Get-InferenceReport))
  exit 0
}

# Settings come from the environment, and the settings file, if there is one, wins, as in agent.sh.
# It's in the local AppData, not the roaming one, so the secret, which belongs to this machine,
# doesn't follow the account to other machines.
$Conf = $env:BIELD_AGENT_CONF
if (-not $Conf) { $Conf = [IO.Path]::Combine([Environment]::GetFolderPath('LocalApplicationData'), 'bield-agent', 'env') }
$Settings = @{
  SERVER_URL = $env:SERVER_URL; SECRET = $env:SECRET; INTERVAL = $env:INTERVAL; INFERENCE_INTERVAL = $env:INFERENCE_INTERVAL
  BIELD_SESSION_HOMES = $env:BIELD_SESSION_HOMES; SESSIONS_DAYS = $env:SESSIONS_DAYS
  SESSIONS_INTERVAL = $env:SESSIONS_INTERVAL; THREADS_INTERVAL = $env:THREADS_INTERVAL
}
if (Test-Path -LiteralPath $Conf -PathType Leaf) {
  foreach ($line in Get-Content -LiteralPath $Conf -Encoding UTF8) {
    if ($line -match '^\s*([A-Z_]+)=(.*)$' -and $Settings.ContainsKey($Matches[1])) {
      $Settings[$Matches[1]] = $Matches[2].Trim() -replace "^'(.*)'$", '$1' -replace '^"(.*)"$', '$1'
    }
  }
}
$Settings.Native = @{}
$Settings.Disk = @{}
if ($Mode -eq 'loop' -and [IO.File]::Exists($Conf)) {
  $dir = [IO.Path]::GetDirectoryName([IO.Path]::GetFullPath($Conf))
  $cacheDir = [IO.DirectoryInfo]::new([IO.Path]::Combine($dir, 'sessions-v1'))
  if (-not $cacheDir.Exists -or -not ($cacheDir.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
    $Settings.Disk.Dir = $cacheDir.FullName
  }
}
if (-not $Settings.BIELD_SESSION_HOMES) { $Settings.BIELD_SESSION_HOMES = $HOME }
# Both readers use the same profiles. Warn once at startup, without logging a user's path.
$Settings.Homes = @(foreach ($entry in ($Settings.BIELD_SESSION_HOMES -split ';')) {
  $path = $entry.Trim()
  if (-not $path) { continue }
  if (-not [IO.Path]::IsPathRooted($path) -or ($env:OS -eq 'Windows_NT' -and $path -notmatch '^[a-z]:[\\/]')) {
    Write-Log 'sessions: skipped an entry in BIELD_SESSION_HOMES. Use an absolute local path for each profile.'
    continue
  }
  $path
})
$defaults = @{ INTERVAL = 15; INFERENCE_INTERVAL = 60; SESSIONS_DAYS = 90; SESSIONS_INTERVAL = 60; THREADS_INTERVAL = 15 }
foreach ($k in $defaults.Keys) {
  $n = 0
  if (-not [int]::TryParse([string]$Settings[$k], [ref]$n) -or $n -lt 1) { $n = $defaults[$k] }
  $Settings[$k] = $n
}
if ($Mode -in 'sessions-print','threads-print') {
  $report = if ($Mode -eq 'sessions-print') { Get-SessionReport $Settings @{} } else { Get-ThreadReport $Settings @{} }
  $sb = New-Object System.Text.StringBuilder
  Write-Json $sb $report
  [Console]::Out.WriteLine($sb.ToString())
  exit 0
}
$ServerUrl = ([string]$Settings.SERVER_URL).TrimEnd('/')
$Secret = [string]$Settings.SECRET
if (-not $ServerUrl) {
  [Console]::Error.WriteLine("SERVER_URL is not set (expected in $Conf)")
  exit 1
}
if (-not $Secret) {
  [Console]::Error.WriteLine("SECRET is not set (expected in $Conf); enroll this machine again from the Agents page in Bield")
  exit 1
}

# Windows PowerShell 5.1 only offers TLS 1.2 when asked.
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
[Net.ServicePointManager]::Expect100Continue = $false

if ($Mode -eq 'once') {
  if (Send-Heartbeat) {
    Write-Output "heartbeat sent to $ServerUrl"
    exit 0
  }
  exit 1
}

while ($true) {
  $delay = $Settings.INTERVAL
  foreach ($reader in $Inf, $Sessions, $Threads) {
    try { Receive-AgentRound $reader } catch { Write-Log "couldn't finish $($reader.Name) round" }
  }
  # A hub that refuses this agent, such as after an admin revoked it, won't change its mind in
  # 15 seconds, so ask every 5 minutes instead.
  if (-not (Send-Heartbeat) -and @(401, 403, 409) -contains $script:Status) { $delay = 300 }
  foreach ($reader in $Inf, $Sessions, $Threads) {
    try { Start-AgentRound $reader $Settings[$reader.Name + '_INTERVAL'] }
    catch { Write-Log "couldn't start $($reader.Name) round" }
  }
  # A refused heartbeat puts the loop to sleep for five minutes. If a scan was
  # in flight, clear its checkpoints as soon as it stops, within that same wait.
  if ($Sessions.ClearDisk -and $Sessions.Stopping.Count) {
    $timer = [Diagnostics.Stopwatch]::StartNew()
    try {
      if (-not $Sessions.Stopping[0].Handle.AsyncWaitHandle.WaitOne([timespan]::FromSeconds($delay))) { continue }
      Receive-AgentRound $Sessions
      Start-AgentRound $Sessions $Settings.SESSIONS_INTERVAL
    } catch { Write-Log "couldn't finish stopping the sessions round" }
    $delay = [Math]::Max(0, $delay - [int]$timer.Elapsed.TotalSeconds)
  }
  Start-Sleep -Seconds $delay
}
