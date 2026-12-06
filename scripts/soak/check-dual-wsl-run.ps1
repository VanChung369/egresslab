# Tests dual-wsl-run.ps1's own functions against stubbed Invoke-Root, Invoke-Lab and Get-Listing that
# record every call. No runtime or controller is touched; the host lock is a temporary file. It exits 1
# on a failure.
$ErrorActionPreference = 'Stop'
$path = Join-Path $PSScriptRoot 'dual-wsl-run.ps1'
$ast = [System.Management.Automation.Language.Parser]::ParseFile($path, [ref]$null, [ref]$null)
$fns = $ast.FindAll({ $args[0] -is [System.Management.Automation.Language.FunctionDefinitionAst] }, $true) |
    Where-Object { $_.Name -in 'Write-Event', 'Open-HostLock', 'Get-StartRefusal', 'Find-Uncertain', 'Remove-OwnedHolds',
        'Remove-OwnedLabs', 'Update-OwnedAfterRecovery', 'Get-LastRecovery', 'Get-Verdict' }
foreach ($f in $fns) { . ([scriptblock]::Create($f.Extent.Text)) }

$events = [IO.Path]::GetTempFileName()
$hostLockPath = [IO.Path]::GetTempFileName()
$OutDir = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
New-Item -ItemType Directory $OutDir | Out-Null
$runId = 'dual-20261203-090000-4242'
$script:calls = @()
$script:rootCodes = @{}
$script:listings = @{}
$script:cleanupFailures = @()
function Invoke-Root([string[]]$RootArgs) {
    $script:calls += "root $($RootArgs -join ' ')"
    $code = 0
    if ($script:rootCodes.ContainsKey($RootArgs[0])) { $code = $script:rootCodes[$RootArgs[0]] }
    @{ code = $code; out = 'stub' }
}
function Close-HostLock { if ($null -ne $script:hostLock) { $script:hostLock.Dispose(); $script:hostLock = $null } }
$script:labCode = 'ok'
function Invoke-Lab([string[]]$LabArgs, [switch]$Local) { $script:calls += "lab $($LabArgs -join ' ')"; @{ ok = ($script:labCode -eq 'ok'); code = $script:labCode; json = $null; note = '' } }
function Get-Listing([string[]]$LabArgs, [switch]$Local) { $script:calls += "list $($LabArgs -join ' ')"; $script:listings[$LabArgs[0]] }
function Start-Sleep { }
$failed = 0
function Check([string]$name, [bool]$ok) { if ($ok) { "ok    $name" } else { "FAIL  $name"; $script:failed++ } }

$A = 'profile_aaaaaaaaaaaaaaaa'; $B = 'profile_bbbbbbbbbbbbbbbb'
$hold = { param($id, $profile) [pscustomobject]@{ id = $id; owner = [pscustomobject]@{ profile_id = $profile } } }

# Start refusal: the host lock, then the runner lock, then the precheck and the journal.
$other = Open-HostLock $hostLockPath
$script:calls = @(); $script:locked = $false
$r = Get-StartRefusal
Check 'host lock held by another run: refusal, nothing called' ($r -eq 'Another run holds the host lock; no cleanup attempted' -and
    $script:calls.Count -eq 0 -and -not $script:locked)
$other.Dispose()

$script:calls = @(); $script:rootCodes = @{ 'lock' = 1 }
$r = Get-StartRefusal; Close-HostLock
Check 'runner lock refused: refusal, not locked, nothing else called' ($r -eq 'Runner lock refused; no cleanup attempted' -and
    -not $script:locked -and ($script:calls -join ',') -eq "root lock $runId")

$script:calls = @(); $script:rootCodes = @{ 'precheck' = 1 }
$r = Get-StartRefusal; Close-HostLock
Check 'precheck refused: refusal, locked (so the caller unlocks), no listing, no lab call' ($r -eq 'Precheck refused; no cleanup attempted' -and
    $script:locked -and ($script:calls -join ',') -eq "root lock $runId,root precheck $runId")

$script:calls = @(); $script:rootCodes = @{}; $script:listings = @{ 'list-reservations' = $null }
$r = Get-StartRefusal; Close-HostLock
Check 'listing failed: refusal' ($r -eq 'Cannot verify existing reservations')

$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $hold 'reservation_foreign' $B)) } }
$script:calls = @()
$r = Get-StartRefusal; Close-HostLock
Check 'a foreign hold in the journal: refusal, no lab call' ($r -eq 'Dedicated benchmark requires an empty journal' -and
    @($script:calls | Where-Object { $_ -like 'lab *' }).Count -eq 0)

$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @() } }
$r = Get-StartRefusal
Check 'empty journal: no refusal, the host lock kept open' ($null -eq $r -and $null -ne $script:hostLock -and $null -eq (Open-HostLock $hostLockPath))
Close-HostLock
$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = $null } }
$r = Get-StartRefusal; Close-HostLock
Check 'null reservations: no refusal' ($null -eq $r)

# Owned teardown: a foreign hold and lab of the same profile stay.
$script:calls = @()
Remove-OwnedHolds @{ $A = 'reservation_mine_a'; $B = 'reservation_mine_b' }
$released = @($script:calls | Where-Object { $_ -like 'lab -approve release-egress *' })
Check 'only owned holds released, by ID' ($released.Count -eq 2 -and ($released -join ',') -notmatch 'foreign' -and
    ($released -join ',') -match 'reservation_mine_a' -and ($released -join ',') -match 'reservation_mine_b')

$script:calls = @()
Remove-OwnedLabs @{ $A = 'egresslab-lab-aaaaaaaaaaaaaaaa' } @()
Check 'only the owned lab deleted, by namespace' (($script:calls -join ',') -eq "lab -approve delete-lab $A egresslab-lab-aaaaaaaaaaaaaaaa")

$script:calls = @()
Remove-OwnedLabs @{ $A = 'egresslab-lab-aaaaaaaaaaaaaaaa'; $B = 'egresslab-lab-bbbbbbbbbbbbbbbb' } @("hold of $B")
Check 'no lab deleted behind an uncertain hold' (($script:calls -join ',') -eq "lab -approve delete-lab $A egresslab-lab-aaaaaaaaaaaaaaaa")
Check 'deleted labs: no cleanup failure' ($script:cleanupFailures.Count -eq 0)

foreach ($code in 'LAB_NOT_FOUND', 'error', 'LAB_BUSY') {
    $script:cleanupFailures = @(); $script:labCode = $code
    Remove-OwnedLabs @{ $A = 'egresslab-lab-aaaaaaaaaaaaaaaa' } @()
    $want = if ($code -eq 'LAB_NOT_FOUND') { 0 } else { 1 }
    Check "delete-lab $code : $want cleanup failure" ($script:cleanupFailures.Count -eq $want)
}
$script:labCode = 'ok'; $script:cleanupFailures = @()

# A failed create or reserve: found means uncertain, never deleted or released here.
$script:uncertain = @(); $script:calls = @()
$script:listings = @{ 'list-labs' = [pscustomobject]@{ labs = @([pscustomobject]@{ profile_id = $A; namespace = 'egresslab-lab-cccccccccccccccc' }) } }
Find-Uncertain 'lab' $A
Check 'a lab listed after a failed create is uncertain, nothing deleted' ($script:uncertain -contains "lab of $A" -and
    @($script:calls | Where-Object { $_ -like 'lab *' }).Count -eq 0)

$script:uncertain = @()
Find-Uncertain 'lab' $B
Check 'nothing listed: not uncertain' ($script:uncertain.Count -eq 0)

$script:uncertain = @(); $script:listings = @{ 'list-reservations' = $null }
Find-Uncertain 'hold' $A
Check 'listing failed after a reserve: uncertain' ($script:uncertain -contains "hold of $A (listing failed)")

$script:uncertain = @(); $script:calls = @()
$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $hold 'reservation_x' $A)) } }
Find-Uncertain 'hold' $A
Check 'a hold listed after a failed reserve is uncertain, nothing released' ($script:uncertain -contains "hold of $A" -and
    @($script:calls | Where-Object { $_ -like 'lab *' }).Count -eq 0)

# A recovered hold: adopted only as the profile's one hold, of the epoch reserved with, and the one
# this run's endpoint for the profile last reported.
$E = 'helper_0123456789abcdef'
$fullHold = { param($id, $profile, $epoch, $ns) [pscustomobject]@{ id = $id; owner = [pscustomobject]@{ profile_id = $profile; helper_epoch = $epoch; namespace = $ns } } }
$serveNames = @{ $A = 'A'; $B = 'B' }
function Set-Reported([string[]]$ids) {
    $lines = @('close_trace pid=1 port=2 at=x elapsed=1s event=relay-start') +
        @($ids | ForEach-Object { "serve-endpoint: recovery: route replaced: reservation $_, same address true, attempts used 1 of 3" })
    Set-Content -Path (Join-Path $OutDir 'serve-A.err') -Value $lines
}
function Reset-Owned { $script:ownedHolds = @{ $A = 'reservation_a1' }; $script:ownedLabs = @{ $A = 'egresslab-lab-aaaaaaaaaaaaaaaa' }; $script:ownedEpochs = @{ $A = $E }; $script:uncertain = @(); Set-Reported @('reservation_a2') }

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a1' $A $E 'egresslab-lab-aaaaaaaaaaaaaaaa')) } }
Update-OwnedAfterRecovery
Check 'owned hold still listed: unchanged' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain.Count -eq 0)

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'egresslab-lab-dddddddddddddddd')) } }
Update-OwnedAfterRecovery
Check 'recovered hold of the same epoch that its endpoint reported: adopted, with its namespace' ($script:ownedHolds[$A] -eq 'reservation_a2' -and
    $script:ownedLabs[$A] -eq 'egresslab-lab-dddddddddddddddd' -and $script:uncertain.Count -eq 0)

foreach ($case in @(@{ name = 'no report'; ids = @() }, @{ name = 'another reservation reported'; ids = @('reservation_a9') },
        @{ name = 'reported, then another recovery'; ids = @('reservation_a2', 'reservation_a9') })) {
    Reset-Owned; Set-Reported $case.ids
    $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'egresslab-lab-dddddddddddddddd')) } }
    Update-OwnedAfterRecovery
    Check "a hold of the epoch, $($case.name): uncertain, not adopted" ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain -contains "hold of $A")
}

Reset-Owned; Remove-Item (Join-Path $OutDir 'serve-A.err')
$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'egresslab-lab-dddddddddddddddd')) } }
Update-OwnedAfterRecovery
Check 'a hold of the epoch, no endpoint error file: uncertain' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain -contains "hold of $A")

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A 'helper_ffffffffffffffff' 'egresslab-lab-dddddddddddddddd')) } }
Update-OwnedAfterRecovery
Check 'a hold of another helper epoch: uncertain, not adopted' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain -contains "hold of $A")

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'egresslab-lab-dddddddddddddddd'), (& $fullHold 'reservation_a3' $A $E 'egresslab-lab-eeeeeeeeeeeeeeee')) } }
Update-OwnedAfterRecovery
Check 'two holds of the profile: uncertain, not adopted' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain -contains "hold of $A")

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'bad namespace')) } }
Update-OwnedAfterRecovery
Check 'a recovered hold with a bad namespace: uncertain' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain -contains "hold of $A")

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @() }; 'list-labs' = [pscustomobject]@{ labs = @() } }
Update-OwnedAfterRecovery
Check 'no hold and no lab of the profile: nothing adopted, nothing uncertain' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain.Count -eq 0)

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @() }; 'list-labs' = [pscustomobject]@{ labs = @([pscustomobject]@{ profile_id = $A; namespace = 'egresslab-lab-ffffffffffffffff' }) } }
Update-OwnedAfterRecovery
Check 'no hold, a lab a stopped recovery left: uncertain, not adopted' ($script:ownedLabs[$A] -eq 'egresslab-lab-aaaaaaaaaaaaaaaa' -and $script:uncertain -contains "lab of $A")

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @() }; 'list-labs' = $null }
Update-OwnedAfterRecovery
Check 'no hold, lab listing failed: uncertain' ($script:uncertain -contains "lab of $A (listing failed)")

# A release that did not succeed: its lab stays.
foreach ($code in 'EGRESS_RELEASE_UNCONFIRMED', 'LAB_BUSY', 'error') {
    Reset-Owned; $script:calls = @(); $script:labCode = $code
    Remove-OwnedHolds $script:ownedHolds
    $script:labCode = 'ok'
    Remove-OwnedLabs $script:ownedLabs $script:uncertain
    Check "release $code : hold uncertain, no lab deleted" ($script:uncertain -contains "hold of $A" -and
        @($script:calls | Where-Object { $_ -like 'lab -approve delete-lab *' }).Count -eq 0)
}
Reset-Owned; $script:labCode = 'EGRESS_RESERVATION_NOT_FOUND'
Remove-OwnedHolds $script:ownedHolds
$script:labCode = 'ok'
Check 'release of a hold already gone: not uncertain' ($script:uncertain.Count -eq 0)

Reset-Owned; $script:listings = @{ 'list-reservations' = $null }
Update-OwnedAfterRecovery
Check 'listing failed after a recovery: uncertain, so its lab is kept' ($script:uncertain -contains "hold of $A (listing failed)")

# Verdicts: all three needed for a pass.
$clean = 'namespaces=0 tables=0 probe_processes=0 proxy_processes=0 socket=0 markers=0'
function Facts { @{ exit_reason = 'completed'; requested = @('smoke', 'soak'); phases = @(@{ name = 'smoke'; exit = 0 }, @{ name = 'soak'; exit = 0 });
    cleanup_failures = @(); uncertain = @(); holds_after = 0; leftovers_code = 0; leftovers = $clean } }
$v = Get-Verdict (Facts)
Check 'everything ran, passed and was removed: pass' ($v.execution_pass -and $v.workload_pass -and $v.cleanup_pass -and $v.pass)

$cases = @(
    @{ name = 'an error stopped the run'; set = { param($f) $f.exit_reason = 'error: phase soak stopped the run' }; want = @($false, $false, $true) },
    @{ name = 'a phase never ran'; set = { param($f) $f.phases = @(@{ name = 'smoke'; exit = 0 }) }; want = @($false, $false, $true) },
    @{ name = 'a phase failed its checks'; set = { param($f) $f.phases = @(@{ name = 'smoke'; exit = 0 }, @{ name = 'soak'; exit = 1 }) }; want = @($true, $false, $true) },
    @{ name = 'a phase without an exit code'; set = { param($f) $f.phases = @(@{ name = 'smoke'; exit = 0 }, @{ name = 'soak'; exit = $null }) }; want = @($true, $false, $true) },
    @{ name = 'a lab not deleted'; set = { param($f) $f.cleanup_failures = @('lab of x (error)') }; want = @($true, $true, $false) },
    @{ name = 'an uncertain hold'; set = { param($f) $f.uncertain = @('hold of x') }; want = @($true, $true, $false) },
    @{ name = 'the holds listing failed'; set = { param($f) $f.holds_after = 'unknown' }; want = @($true, $true, $false) },
    @{ name = 'an owned hold still listed'; set = { param($f) $f.holds_after = 1 }; want = @($true, $true, $false) },
    @{ name = 'leftovers unreadable'; set = { param($f) $f.leftovers_code = 1; $f.leftovers = 'unreadable: nft list tables' }; want = @($true, $true, $false) },
    @{ name = 'leftovers unreadable with exit 0'; set = { param($f) $f.leftovers = '' }; want = @($true, $true, $false) },
    @{ name = 'a table left'; set = { param($f) $f.leftovers = 'namespaces=0 tables=1 probe_processes=0 proxy_processes=0 socket=0 markers=0' }; want = @($true, $true, $false) },
    @{ name = 'a marker left'; set = { param($f) $f.leftovers = 'namespaces=0 tables=0 probe_processes=0 proxy_processes=0 socket=0 markers=1' }; want = @($true, $true, $false) }
)
foreach ($case in $cases) {
    $f = Facts; & $case.set $f
    $v = Get-Verdict $f
    Check "$($case.name): execution $($case.want[0]), workload $($case.want[1]), cleanup $($case.want[2]), no pass" (
        $v.execution_pass -eq $case.want[0] -and $v.workload_pass -eq $case.want[1] -and $v.cleanup_pass -eq $case.want[2] -and -not $v.pass)
}

"failed: $failed"
Remove-Item $events, $hostLockPath -ErrorAction SilentlyContinue
Remove-Item -Recurse $OutDir -ErrorAction SilentlyContinue
if ($failed -gt 0) { exit 1 }
