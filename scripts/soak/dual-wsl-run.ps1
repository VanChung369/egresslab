# Two holds on Windows and WSL2, then the chosen phases, then the teardown in finally (the procedure of
# Steps 45B.2, 46D.6B and 46D.6C). Each run needs the user's approval for the holds. Start it detached
# (Start-Process): it outlives the shell that started it.
#
# Before it: both profiles staged (wsl-root.sh stage PROFILE FILE, with no helper running), the
# runtime installed (wsl-root.sh install SRC BACKUP), and no leftovers (wsl-root.sh precheck). It
# creates two SOCKS5 endpoints through the controller API on ports 1080 and 1081, and deletes them.
#
# Phases, in the order given:
#   smoke           dual-wsl-smoke.ps1, -SmokeRounds rounds
#   T1-close-4x4    controlled origin only: close, delay and hold, 4:4 x 65536 B, one round each;
#   T2-delay-4x4      hold is followed by 90 s for the origin's holds to end
#   T3-hold-4x4
#   ramp-4x4        4:4 and 8:8 x 256 KiB at 32 KiB/s, one round
#   ramp-8x8
#   T4-12x12        12:12 and 24:8 x 256 KiB at 32 KiB/s, three rounds
#   T6-24x8
#   T5-churn-16x16  16:16 x 64 KiB, unlimited, twenty rounds
# With -Origin, every load phase runs dual-tunnel-load.py --controlled against it (close unless the
# phase names a mode), with the token from EGRESSLAB_BENCH_TOKEN and -OriginCaCert for a test origin's
# own CA; without it, against -DownloadUrl. -TraceDial starts the helper with -trace-proxy-dial and
# summarizes each load phase's dial stages (dial-trace-summary.py) into PHASE-dial.txt; -TraceClose
# starts the endpoints with EGRESSLAB_TRACE_CLOSE=1, their trace in serve-A.err and serve-B.err.
#
# It writes events, codes, counts and short hashes only: never an address, a key, the token or a
# credential. The serve-endpoint outputs hold the SOCKS credentials until the teardown deletes them.
param(
    [Parameter(Mandatory)][string]$ControllerDir,
    [Parameter(Mandatory)][string]$ProfileA,
    [Parameter(Mandatory)][string]$ProfileB,
    [Parameter(Mandatory)][string]$OutDir,
    [string[]]$Phases = @('smoke'),
    [string]$Distro = 'Ubuntu-22.04',
    [ValidateSet(2, 4, 8)][int]$TunnelSlots = 2,
    [ValidateRange(2, 100)][int]$SmokeRounds = 20,
    [string]$Origin = '',
    [string]$OriginCaCert = '',
    [string]$DownloadUrl = 'https://speed.cloudflare.com/__down?bytes={0}',
    [int]$PhaseGap = 65,
    [switch]$TraceDial,
    [switch]$TraceClose
)

# Not Stop: in Windows PowerShell 5.1, 2>&1 on a native command turns its stderr into terminating errors.
$ErrorActionPreference = 'Continue'

$catalog = [ordered]@{
    'smoke'          = $null
    'T1-close-4x4'   = @{ layout = '4:4'; mode = 'close'; bytes = 65536; rate = 0; rounds = 1; after = 0 }
    'T2-delay-4x4'   = @{ layout = '4:4'; mode = 'delay'; bytes = 65536; rate = 0; rounds = 1; after = 0 }
    'T3-hold-4x4'    = @{ layout = '4:4'; mode = 'hold'; bytes = 65536; rate = 0; rounds = 1; after = 90 }
    'ramp-4x4'       = @{ layout = '4:4'; mode = 'close'; bytes = 262144; rate = 32; rounds = 1; after = 0 }
    'ramp-8x8'       = @{ layout = '8:8'; mode = 'close'; bytes = 262144; rate = 32; rounds = 1; after = 0 }
    'T4-12x12'       = @{ layout = '12:12'; mode = 'close'; bytes = 262144; rate = 32; rounds = 3; after = 0 }
    'T6-24x8'        = @{ layout = '24:8'; mode = 'close'; bytes = 262144; rate = 32; rounds = 3; after = 0 }
    'T5-churn-16x16' = @{ layout = '16:16'; mode = 'close'; bytes = 65536; rate = 0; rounds = 20; after = 0 }
}

foreach ($name in $Phases) {
    if (-not $catalog.Contains($name)) { throw "Unknown phase: $name" }
    if ($name -match '^T[123]-' -and $Origin -eq '') { throw "$name needs -Origin" }
}
if ($ProfileA -eq $ProfileB) { throw 'Two distinct profiles required' }
if ($OriginCaCert -ne '' -and $Origin -eq '') { throw '-OriginCaCert needs -Origin' }
if ($Origin -ne '' -and $env:EGRESSLAB_BENCH_TOKEN -notmatch '^[0-9a-f]{64}$') { throw '-Origin needs EGRESSLAB_BENCH_TOKEN' }

$lab = Join-Path $ControllerDir 'egresslab-controller-lab.exe'
$api = Join-Path $ControllerDir 'egresslab-controller.exe'
New-Item -ItemType Directory -Force $OutDir | Out-Null
$events = Join-Path $OutDir 'events.log'

function Write-Event([string]$text) { "$((Get-Date).ToString('yyyy-MM-ddTHH:mm:ss')) $text" | Add-Content -Path $events -Encoding utf8 }

# Keep the machine awake while this process runs (ES_CONTINUOUS | ES_SYSTEM_REQUIRED).
Add-Type -Namespace DualRun -Name Power -MemberDefinition @'
[DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint flags);
'@
[void][DualRun.Power]::SetThreadExecutionState(0x80000001)

function ConvertTo-WslPath([string]$path) { (wsl.exe -d $Distro -- wslpath -a ($path -replace '\\', '/')).Trim() }
$rootScript = ConvertTo-WslPath (Join-Path $PSScriptRoot 'wsl-root.sh')
$traceSummary = ConvertTo-WslPath (Join-Path $PSScriptRoot 'dial-trace-summary.py')
$loadScript = Join-Path $PSScriptRoot 'dual-tunnel-load.py'
$smokeScript = Join-Path $PSScriptRoot 'dual-wsl-smoke.ps1'

function Invoke-Root([string[]]$RootArgs) {
    $out = wsl.exe -d $Distro -u root -- bash $rootScript @RootArgs 2>&1
    return @{ code = $LASTEXITCODE; out = (($out | ForEach-Object { "$_" }) -join "`n").Trim() }
}

function Invoke-Lab([string[]]$LabArgs, [switch]$Local) {
    if ($Local) { $out = & $lab @LabArgs 2>&1 } else { $out = & $lab -runtime wsl -wsl-distro $Distro @LabArgs 2>&1 }
    $text = ($out | ForEach-Object { "$_" }) -join "`n"
    $json = $null
    if ($LASTEXITCODE -eq 0) { try { $json = $text | ConvertFrom-Json } catch { } }
    $code = if ($LASTEXITCODE -eq 0) { 'ok' } elseif ($text -cmatch 'controller-lab: (?:[a-z][a-z -]*: )*([A-Z][A-Z_]{2,}):') { $Matches[1] } else { 'error' }
    $busyNote = if ($text -match 'monitor check must run first') { ' (another profile''s monitor check first)' } else { '' }
    return @{ ok = ($LASTEXITCODE -eq 0); json = $json; code = $code; note = $busyNote }
}

# Repeats only an answer that says nothing happened: LAB_BUSY, and EVIDENCE_UNAVAILABLE for a probe.
function Invoke-Step([string]$what, [string[]]$LabArgs, [string[]]$retry = @('LAB_BUSY'), [int]$tries = 12, [int]$gap = 5) {
    for ($i = 1; $i -le $tries; $i++) {
        $r = Invoke-Lab $LabArgs
        Write-Event "$what try $i : $($r.code)$($r.note)"
        if ($r.ok) { return $r }
        if ($retry -notcontains $r.code) { throw "$what failed: $($r.code)" }
        Start-Sleep -Seconds $gap
    }
    throw "$what still refused after $tries tries"
}

# A supervisor can hold the journal for a moment after a serve process stops, so a listing is
# retried (as dual-tunnel-recovery.py's read_holds does); one that never answers is logged.
function Get-Listing([string[]]$LabArgs, [switch]$Local) {
    for ($i = 1; $i -le 15; $i++) {
        $r = Invoke-Lab $LabArgs -Local:$Local
        if ($null -ne $r.json) { return $r.json }
        Start-Sleep -Seconds 1
    }
    Write-Event "$($LabArgs -join ' ') failed: $($r.code)"
    return $null
}

function Invoke-Api([scriptblock]$body) {
    $p = Start-Process $api -WindowStyle Hidden -PassThru
    try {
        for ($i = 0; $i -lt 50; $i++) { try { Invoke-RestMethod http://127.0.0.1:8787/api/v1/profiles -TimeoutSec 2 | Out-Null; break } catch { Start-Sleep -Milliseconds 200 } }
        & $body
    } finally { Stop-Process -Id $p.Id -ErrorAction SilentlyContinue; $p.WaitForExit(5000) | Out-Null }
}

$stamp = (Get-Date).ToString('yyyyMMdd-HHmmss')
$helperLog = "/root/egresslab-dual-$stamp.log"
$journal = Join-Path $env:APPDATA 'EgressLab\egress-reservations.journal'
$authority = Join-Path $env:APPDATA 'EgressLab\reservation-authority.json'
$summary = [ordered]@{ started = (Get-Date).ToString('o'); phases_requested = $Phases; tunnel_slots = $TunnelSlots;
    trace_dial = [bool]$TraceDial; trace_close = [bool]$TraceClose; controlled = ($Origin -ne '');
    journal_bytes_start = (Get-Item $journal).Length; authority_sha_start = (Get-FileHash $authority).Hash.Substring(0, 12);
    helper_sha = ((wsl.exe -d $Distro -u root -- sha256sum /usr/local/bin/egresslab-helper) -split ' ')[0].Substring(0, 8);
    curl = (Get-Command curl.exe).Source; phases = @() }
$helper = $null; $clock = $null; $serves = @(); $endpointIds = @{}; $exitReason = 'completed'

try {
    $check = Invoke-Root @('precheck')
    Write-Event "precheck: $($check.code) $($check.out)"
    if ($check.code -ne 0) { throw 'precheck refused' }
    $uid = (wsl.exe -d $Distro -- id -u).Trim(); $gid = (wsl.exe -d $Distro -- id -g).Trim()

    Invoke-Api {
        foreach ($pair in @(@($ProfileA, 1080, 'A'), @($ProfileB, 1081, 'B'))) {
            $e = Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8787/api/v1/endpoints -ContentType 'application/json' `
                -Body (@{ name = "Dual $($pair[2]) $stamp"; protocol = 'socks5'; profile_id = $pair[0]; port = $pair[1] } | ConvertTo-Json)
            $script:endpointIds[$pair[2]] = $e.id
            Write-Event "endpoint $($pair[2]): $($e.id) on $($pair[1])"
        }
    }

    $helperArgs = "-d $Distro -u root -- bash `"$rootScript`" start-helper $helperLog $uid $gid $TunnelSlots"
    if ($TraceDial) { $helperArgs += ' trace' }
    $helper = Start-Process wsl.exe -ArgumentList $helperArgs -WindowStyle Hidden -PassThru
    if ((Invoke-Root @('wait-helper')).code -ne 0) { throw 'helper did not start' }
    Write-Event "helper started ($TunnelSlots slots$(if ($TraceDial) { ', dial trace' }))"

    $clock = Start-Process wsl.exe -ArgumentList "-d $Distro -- bash `"$rootScript`" clocksteps 14400" `
        -RedirectStandardOutput (Join-Path $OutDir 'clocksteps.log') -WindowStyle Hidden -PassThru

    foreach ($pair in @(@('A', $ProfileA), @('B', $ProfileB))) {
        $name = $pair[0]; $id = $pair[1]
        $c = Invoke-Step "create $name" @('-approve', 'create-lab', $id)
        $ns = $c.json.namespace
        $s = Invoke-Step "stage-info $name" @('stage-info', $id)
        Invoke-Step "connect $name" @('-approve', 'connect-tunnel', $id, $ns, $s.json.stage_id) | Out-Null
        Invoke-Step "probe $name" @('-approve', 'probe-egress-multi', $id, $ns) @('EVIDENCE_UNAVAILABLE', 'LAB_BUSY') 8 5 | Out-Null
        Invoke-Step "reserve $name" @('-approve', 'reserve-egress', $id, $ns) @('LAB_BUSY', 'RESERVATION_BUSY') | Out-Null
        Write-Event "hold $name prepared"
    }

    if ($TraceClose) { $env:EGRESSLAB_TRACE_CLOSE = '1' }
    foreach ($name in 'A', 'B') {
        $out = Join-Path $OutDir "serve-$name.json"; $err = Join-Path $OutDir "serve-$name.err"
        $p = Start-Process $lab -ArgumentList "-approve serve-endpoint $($endpointIds[$name])" -RedirectStandardOutput $out -RedirectStandardError $err -WindowStyle Hidden -PassThru
        [void]$p.Handle
        $serves += $p
        for ($i = 0; $i -lt 100 -and -not ((Test-Path $out) -and (Get-Content $out -Raw) -match 'password'); $i++) { Start-Sleep -Milliseconds 200 }
        if (-not ((Test-Path $out) -and (Get-Content $out -Raw) -match 'password')) { throw "serve-endpoint $name did not start" }
        Write-Event "endpoint $name serving$(if ($TraceClose) { ' (close trace on)' })"
    }
    if ($TraceClose) { Remove-Item Env:EGRESSLAB_TRACE_CLOSE }

    $env:EGRESSLAB_BENCH_ORIGIN = $Origin
    $first = $true
    foreach ($name in $Phases) {
        if (-not $first) { Start-Sleep -Seconds $PhaseGap }
        $first = $false
        $phase = $catalog[$name]
        $log = Join-Path $OutDir "$name.txt"
        $from = [int](Invoke-Root @('loglines', $helperLog)).out + 1
        Write-Event "phase $name start"

        if ($null -eq $phase) {
            & powershell -NoProfile -ExecutionPolicy Bypass -File $smokeScript -ControllerDir $ControllerDir `
                -ProfileA $ProfileA -ProfileB $ProfileB -EndpointA $endpointIds['A'] -EndpointB $endpointIds['B'] `
                -Rounds $SmokeRounds -OutFile (Join-Path $OutDir 'smoke.csv') *> $log
            $code = $LASTEXITCODE
        } else {
            $loadArgs = @('-B', $loadScript, '--controller', $lab, '--wsl-distro', $Distro,
                '--target', $ProfileA, $endpointIds['A'], '--target', $ProfileB, $endpointIds['B'],
                '--layout', $phase.layout, '--bytes', $phase.bytes, '--rate-kib', $phase.rate, '--rounds', $phase.rounds,
                '--gap', 1, '--out', (Join-Path $OutDir $name))
            if ($Origin -ne '') {
                $loadArgs += @('--controlled', '--url', "$Origin/$($phase.mode)/$($phase.bytes)")
                if ($OriginCaCert -ne '') { $loadArgs += @('--origin-cacert', $OriginCaCert) }
            } else {
                $loadArgs += @('--url', ($DownloadUrl -f $phase.bytes))
            }
            # The load script takes the token out of its own environment; this process keeps it for the next phase.
            & python @loadArgs *> $log
            $code = $LASTEXITCODE
        }

        $to = [int](Invoke-Root @('loglines', $helperLog)).out
        $tail = ((Get-Content $log -ErrorAction SilentlyContinue | Select-Object -Last 2) -join ' | ')
        Write-Event "phase $name exit $code (helper log lines $from-$to) : $tail"
        $summary.phases += @{ name = $name; exit = $code; helper_log_lines = "$from-$to" }

        if ($TraceDial -and $null -ne $phase -and $to -ge $from) {
            $dial = wsl.exe -d $Distro -u root -- python3 -I $traceSummary --lines "${from}:$to" $helperLog 2>&1
            ($dial | ForEach-Object { "$_" }) | Set-Content (Join-Path $OutDir "$name-dial.txt") -Encoding utf8
        }

        if ($null -ne $phase -and $phase.after -gt 0) {
            Write-Event "waiting $($phase.after) s for the origin's holds"
            Start-Sleep -Seconds $phase.after
        }

        # Downloads that did not complete still leave the holds as they were; anything else ends the run.
        # Windows PowerShell wraps a native stderr line, so the whole log is searched, not its tail.
        $incomplete = Select-String -Path $log -Pattern 'FAIL: \d+ of \d+ downloads did not complete' -Quiet
        if ($code -ne 0 -and -not $incomplete) { throw "phase $name stopped the run" }
    }

    $inv = Invoke-Root @('inventory'); Write-Event "inventory after the phases: $($inv.out)"
} catch {
    $exitReason = "error: $($_.Exception.Message)"
    Write-Event $exitReason
} finally {
    Write-Event "teardown ($exitReason)"
    foreach ($p in $serves) { if ($null -ne $p -and -not $p.HasExited) { Stop-Process -Id $p.Id -ErrorAction SilentlyContinue } }

    $holds = Get-Listing @('list-reservations') -Local
    foreach ($hold in @($holds.reservations | Where-Object { $_.owner.profile_id -in @($ProfileA, $ProfileB) })) {
        for ($i = 1; $i -le 6; $i++) {
            $released = Invoke-Lab @('-approve', 'release-egress', $hold.id)
            Write-Event "release $($hold.owner.profile_id) try $i : $($released.code)$($released.note), generation retired: $($released.json.revoked_lease.generation_retired)"
            if ($released.code -ne 'LAB_BUSY') { break }
            Start-Sleep -Seconds 5
        }
    }

    $labsNow = Get-Listing @('list-labs')
    foreach ($item in @($labsNow.labs | Where-Object { $_.profile_id -in @($ProfileA, $ProfileB) })) {
        for ($i = 1; $i -le 6; $i++) {
            $deleted = Invoke-Lab @('-approve', 'delete-lab', $item.profile_id, $item.namespace)
            Write-Event "delete-lab $($item.profile_id) try $i : $($deleted.code)$($deleted.note)"
            if ($deleted.code -ne 'LAB_BUSY') { break }
            Start-Sleep -Seconds 5
        }
    }

    if ($endpointIds.Count -gt 0) {
        try {
            Invoke-Api {
                foreach ($k in @($endpointIds.Keys)) {
                    try {
                        Invoke-RestMethod -Method Delete -Uri "http://127.0.0.1:8787/api/v1/endpoints/$($endpointIds[$k])" | Out-Null
                        Write-Event "endpoint $k deleted"
                    } catch { Write-Event "endpoint $k delete failed: $($_.Exception.Message)" }
                }
            }
        } catch { Write-Event "endpoint delete failed: $($_.Exception.Message)" }
    }

    if ($null -ne $helper) {
        $counts = (Invoke-Root @('logcounts', $helperLog, '0')).out
        Write-Event "helper log counts: $counts"
        Write-Event "helper stop: $((Invoke-Root @('stop-helper')).code)"
        $helper.WaitForExit(30000) | Out-Null
    }
    if ($null -ne $clock -and -not $clock.HasExited) { Stop-Process -Id $clock.Id -ErrorAction SilentlyContinue }

    $after = Get-Listing @('list-reservations') -Local
    if ($null -eq $after) {
        $summary.holds_after = 'unknown'
    } else {
        $summary.holds_after = @($after.reservations | Where-Object { $_.owner.profile_id -in @($ProfileA, $ProfileB) }).Count
        $summary.holds_after_all = @($after.reservations).Count
    }
    $summary.ended = (Get-Date).ToString('o')
    $summary.exit_reason = $exitReason
    $summary.helper_log = $helperLog
    $summary.journal_bytes_end = (Get-Item $journal).Length
    $summary.authority_sha_end = (Get-FileHash $authority).Hash.Substring(0, 12)
    $summary.leftovers = (Invoke-Root @('leftovers')).out
    $summary.inventory_end = (Invoke-Root @('inventory')).out
    $summary | ConvertTo-Json -Depth 4 | Set-Content (Join-Path $OutDir 'summary.json') -Encoding utf8

    Remove-Item (Join-Path $OutDir 'serve-A.json'), (Join-Path $OutDir 'serve-B.json') -ErrorAction SilentlyContinue
    Write-Event 'done'
    [void][DualRun.Power]::SetThreadExecutionState(0x80000000)
}
