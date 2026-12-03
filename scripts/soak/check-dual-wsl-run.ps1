# dual-wsl-run.ps1's start refusal, owned teardown and adoption of a recovered hold, taken from the
# script itself, against stubbed Invoke-Root, Invoke-Lab and Get-Listing that record every call. No
# runtime or controller is touched. It prints ok or FAIL per case and "failed: N", and exits 1 on a
# failure.
$ErrorActionPreference = 'Stop'
$path = Join-Path $PSScriptRoot 'dual-wsl-run.ps1'
$ast = [System.Management.Automation.Language.Parser]::ParseFile($path, [ref]$null, [ref]$null)
$fns = $ast.FindAll({ $args[0] -is [System.Management.Automation.Language.FunctionDefinitionAst] }, $true) |
    Where-Object { $_.Name -in 'Write-Event', 'Get-StartRefusal', 'Find-Uncertain', 'Remove-OwnedHolds', 'Remove-OwnedLabs', 'Update-OwnedAfterRecovery' }
foreach ($f in $fns) { . ([scriptblock]::Create($f.Extent.Text)) }

$events = [IO.Path]::GetTempFileName()
$script:calls = @()
$script:rootCode = 0
$script:listings = @{}
function Invoke-Root([string[]]$RootArgs) { $script:calls += "root $($RootArgs -join ' ')"; @{ code = $script:rootCode; out = 'stub' } }
$script:labCode = 'ok'
function Invoke-Lab([string[]]$LabArgs, [switch]$Local) { $script:calls += "lab $($LabArgs -join ' ')"; @{ ok = ($script:labCode -eq 'ok'); code = $script:labCode; json = $null; note = '' } }
function Get-Listing([string[]]$LabArgs, [switch]$Local) { $script:calls += "list $($LabArgs -join ' ')"; $script:listings[$LabArgs[0]] }
function Start-Sleep { }
$failed = 0
function Check([string]$name, [bool]$ok) { if ($ok) { "ok    $name" } else { "FAIL  $name"; $script:failed++ } }

$A = 'profile_aaaaaaaaaaaaaaaa'; $B = 'profile_bbbbbbbbbbbbbbbb'
$hold = { param($id, $profile) [pscustomobject]@{ id = $id; owner = [pscustomobject]@{ profile_id = $profile } } }

# Start refusal.
$script:calls = @(); $script:rootCode = 1
$r = Get-StartRefusal
Check 'precheck refused: refusal, no listing, no lab call' ($r -eq 'Precheck refused; no cleanup attempted' -and
    @($script:calls | Where-Object { $_ -notlike 'root precheck' }).Count -eq 0)

$script:calls = @(); $script:rootCode = 0; $script:listings = @{ 'list-reservations' = $null }
Check 'listing failed: refusal' ((Get-StartRefusal) -eq 'Cannot verify existing reservations')

$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $hold 'reservation_foreign' $B)) } }
$script:calls = @()
Check 'a foreign hold in the journal: refusal, no lab call' ((Get-StartRefusal) -eq 'Dedicated benchmark requires an empty journal' -and
    @($script:calls | Where-Object { $_ -like 'lab *' }).Count -eq 0)

$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @() } }
Check 'empty journal: no refusal' ($null -eq (Get-StartRefusal))
$script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = $null } }
Check 'null reservations: no refusal' ($null -eq (Get-StartRefusal))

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

# A recovered hold: adopted only as the profile's one hold, of the epoch reserved with.
$E = 'helper_0123456789abcdef'
$fullHold = { param($id, $profile, $epoch, $ns) [pscustomobject]@{ id = $id; owner = [pscustomobject]@{ profile_id = $profile; helper_epoch = $epoch; namespace = $ns } } }
function Reset-Owned { $script:ownedHolds = @{ $A = 'reservation_a1' }; $script:ownedLabs = @{ $A = 'egresslab-lab-aaaaaaaaaaaaaaaa' }; $script:ownedEpochs = @{ $A = $E }; $script:uncertain = @() }

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a1' $A $E 'egresslab-lab-aaaaaaaaaaaaaaaa')) } }
Update-OwnedAfterRecovery
Check 'owned hold still listed: unchanged' ($script:ownedHolds[$A] -eq 'reservation_a1' -and $script:uncertain.Count -eq 0)

Reset-Owned; $script:listings = @{ 'list-reservations' = [pscustomobject]@{ reservations = @((& $fullHold 'reservation_a2' $A $E 'egresslab-lab-dddddddddddddddd')) } }
Update-OwnedAfterRecovery
Check 'recovered hold of the same epoch: adopted, with its namespace' ($script:ownedHolds[$A] -eq 'reservation_a2' -and
    $script:ownedLabs[$A] -eq 'egresslab-lab-dddddddddddddddd' -and $script:uncertain.Count -eq 0)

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

"failed: $failed"
Remove-Item $events -ErrorAction SilentlyContinue
if ($failed -gt 0) { exit 1 }
