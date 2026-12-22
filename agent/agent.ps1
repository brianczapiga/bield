# SPDX-License-Identifier: MIT
# Bield agent for Windows: sends a metrics heartbeat to the hub every INTERVAL seconds, the same
# heartbeat as agent.sh. Runs on Windows PowerShell 5.1, which comes with Windows, and reads
# everything from CIM and the performance counters it serves, so it needs no modules.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File agent.ps1 -Print
#
# -Print (or --print) shows the heartbeat and sends nothing. -Once (or --once) sends one and
# says what the hub answered. -InferencePrint (or --inference-print) shows the report of the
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
    '^--?inference-?print$' { $Mode = 'inference-print' }
    default {
      [Console]::Error.WriteLine("unknown option: $a (use -Print, -Once or -InferencePrint)")
      exit 2
    }
  }
}

# Finding model runners, which the hub turns on in its answers to heartbeats. The state of the
# rounds that find them and send the report, kept in memory: see Start-InferenceRound.
$Inf = @{
  On = $false; Active = $false; Next = [datetime]::MinValue; Backoff = [datetime]::MinValue
  Sent = ''; Refused = ''; Want = $false; Beat = $null; Job = $null; Runspace = $null
  Stopping = (New-Object System.Collections.Generic.List[object])
}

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
  } elseif ($Value -is [double] -or $Value -is [single] -or $Value -is [decimal]) {
    if ([double]::IsNaN($Value) -or [double]::IsInfinity($Value)) { [void]$Sb.Append('null') }
    else { [void]$Sb.Append($Value.ToString('0.##', $inv)) }
  } else {
    [void]$Sb.Append(([IFormattable]$Value).ToString($null, $inv))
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
  $tc = 0.0; $tm = [long]0
  foreach ($r in $rows) {
    $tc += $r.Cpu; $tm += $r.Mem
    if (-not $chosen[$r.Index]) { continue }
    $p = $info[$r.Pid]
    $user = ''
    if ($p) { $user = [string](Read-Value { (Invoke-CimMethod -InputObject $p -MethodName GetOwner).User }) }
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
  $processes = @(Read-Value { Get-CimInstance Win32_Process -Property Handle, ProcessId, Name, CommandLine, ExecutablePath })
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
  if ($script:Status -ge 200 -and $script:Status -lt 300) {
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
# ports, is for tests. These functions run in a runspace of their own too (Start-InferenceRound),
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
  try { [Threading.Thread]::CurrentThread.Priority = [Threading.ThreadPriority]::BelowNormal } catch { }
  $out = @{ Sent = $Sent; Refused = $Refused; ClearWant = $false; Backoff = $false }
  $body = [Text.Encoding]::UTF8.GetBytes((Get-InferenceReport))
  $sha = [Security.Cryptography.SHA256]::Create()
  $hash = -join ($sha.ComputeHash($body) | ForEach-Object { $_.ToString('x2') })
  $sha.Dispose()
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

# Keeps what the last round, if it ended, found and sent: the heartbeat's field is the hash of
# the last report the hub took, or none for 10 minutes after a hub that has no route for reports.
function Receive-InferenceRound {
  # ToArray, as @() of an empty List[object] fails in PowerShell 7.
  foreach ($s in $Inf.Stopping.ToArray()) {
    if ($s.Handle.IsCompleted) { $s.PS.Dispose(); if ($s.Runspace) { $s.Runspace.Dispose() }; [void]$Inf.Stopping.Remove($s) }
  }
  $j = $Inf.Job
  if (-not $j -or -not $j.Handle.IsCompleted) { return }
  $Inf.Job = $null
  $r = $null
  try { $r = @($j.PS.EndInvoke($j.Handle))[-1] } catch { }
  $j.PS.Dispose()
  if (-not $r) { return }
  $Inf.Sent = [string]$r.Sent
  $Inf.Refused = [string]$r.Refused
  if ($r.ClearWant) { $Inf.Want = $false }
  if ($r.Backoff) { $Inf.Backoff = (Get-Date).AddSeconds(600); $Inf.Beat = $null }
  else { $Inf.Beat = $Inf.Sent }
}

# After a heartbeat that said finding is on, starts a round in a runspace of its own, not more
# often than INFERENCE_INTERVAL, so that a slow runner never makes a heartbeat late. When finding
# goes off, the round still going is stopped, so no port is asked anything more, and what was
# found and sent is forgotten.
function Start-InferenceRound {
  if (-not $Inf.On) {
    if ($Inf.Active) {
      if ($Inf.Job) {
        [void]$Inf.Job.PS.BeginStop($null, $null)
        $Inf.Job.Runspace = $Inf.Runspace
        $Inf.Stopping.Add($Inf.Job)
        $Inf.Job = $null
        $Inf.Runspace = $null
      }
      $Inf.Sent = ''; $Inf.Refused = ''; $Inf.Want = $false; $Inf.Beat = $null; $Inf.Active = $false
    }
    return
  }
  $Inf.Active = $true
  $now = Get-Date
  if ($now -lt $Inf.Next -or $Inf.Job) { return }
  $Inf.Next = $now.AddSeconds($InferenceInterval)
  if ($now -lt $Inf.Backoff) { return }
  if (-not $Inf.Runspace) {
    # The functions of this script, and any a test defined in place of a cmdlet.
    $iss = [Management.Automation.Runspaces.InitialSessionState]::CreateDefault()
    foreach ($f in @(Get-ChildItem Function: | Where-Object { $_.ScriptBlock.File -and -not $_.Module })) {
      $iss.Commands.Add((New-Object Management.Automation.Runspaces.SessionStateFunctionEntry -ArgumentList $f.Name, $f.Definition))
    }
    $Inf.Runspace = [runspacefactory]::CreateRunspace($iss)
    $Inf.Runspace.Open()
  }
  $ps = [powershell]::Create()
  $ps.Runspace = $Inf.Runspace
  [void]$ps.AddScript('$ErrorActionPreference = ''Stop''; Invoke-InferenceRound @args')
  foreach ($x in @($ServerUrl, $Secret, $Inf.Want, $Inf.Sent, $Inf.Refused)) { [void]$ps.AddArgument($x) }
  $Inf.Job = @{ PS = $ps; Handle = $ps.BeginInvoke(); Runspace = $null }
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
$Settings = @{ SERVER_URL = $env:SERVER_URL; SECRET = $env:SECRET; INTERVAL = $env:INTERVAL; INFERENCE_INTERVAL = $env:INFERENCE_INTERVAL }
if (Test-Path -LiteralPath $Conf -PathType Leaf) {
  foreach ($line in Get-Content -LiteralPath $Conf) {
    if ($line -match '^\s*([A-Z_]+)=(.*)$' -and $Settings.ContainsKey($Matches[1])) {
      $Settings[$Matches[1]] = $Matches[2].Trim() -replace "^'(.*)'$", '$1' -replace '^"(.*)"$', '$1'
    }
  }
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
$Interval = 0
if (-not [int]::TryParse([string]$Settings.INTERVAL, [ref]$Interval) -or $Interval -lt 1) { $Interval = 15 }
$InferenceInterval = 0
if (-not [int]::TryParse([string]$Settings.INFERENCE_INTERVAL, [ref]$InferenceInterval) -or $InferenceInterval -lt 1) { $InferenceInterval = 60 }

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
  $delay = $Interval
  # Finding runners never stops the heartbeats.
  try { Receive-InferenceRound } catch { Write-Log "inference: $_" }
  # A hub that refuses this agent, such as after an admin revoked it, won't change its mind in
  # 15 seconds, so ask every 5 minutes instead.
  if (-not (Send-Heartbeat) -and @(401, 403, 409) -contains $script:Status) { $delay = 300 }
  try { Start-InferenceRound } catch { Write-Log "inference: $_" }
  Start-Sleep -Seconds $delay
}
