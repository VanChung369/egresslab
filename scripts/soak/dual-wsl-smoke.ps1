# Two endpoints of two profiles in one WSL2 runtime, tested at the same time: every request must come
# out at its own profile's reserved address. Starts and stops no helper and changes no reservation;
# both holds and both serve-endpoint processes must already exist.
param(
    [Parameter(Mandatory)][string]$ControllerDir,
    [Parameter(Mandatory)][string]$ProfileA,
    [Parameter(Mandatory)][string]$ProfileB,
    [Parameter(Mandatory)][string]$EndpointA,
    [Parameter(Mandatory)][string]$EndpointB,

    [ValidateRange(2, 100)]
    [int]$Rounds = 20,

    [string]$OutFile = (Join-Path $env:TEMP ("dual-wsl-smoke-{0}.csv" -f (Get-Date -Format 'yyyyMMdd-HHmmss')))
)

$ErrorActionPreference = 'Stop'

$lab = Join-Path $ControllerDir 'egresslab-controller-lab.exe'

function Read-Lab([string[]]$LabArgs) {
    $raw = & $lab @LabArgs

    if ($LASTEXITCODE -ne 0) {
        throw "Controller command failed: $($LabArgs[0])"
    }

    # Windows PowerShell 5.1 parses each piped line on its own.
    return ((@($raw) | ForEach-Object { "$_" }) -join "`n") | ConvertFrom-Json
}

function Read-Hold($Holds, [string]$ProfileId) {
    $found = @($Holds.reservations | Where-Object { $_.owner.profile_id -eq $ProfileId })

    if ($found.Count -ne 1) {
        throw "Expected exactly one reservation for $ProfileId, found $($found.Count)"
    }

    return $found[0]
}

if ($ProfileA -eq $ProfileB -or $EndpointA -eq $EndpointB) {
    throw 'Two distinct profiles and endpoints required'
}

$before = Read-Lab @('list-reservations')

$a = Read-Hold $before $ProfileA
$b = Read-Hold $before $ProfileB

if (
    $a.owner.runtime_id -ne $b.owner.runtime_id -or
    $a.owner.helper_epoch -ne $b.owner.helper_epoch -or
    $a.owner.namespace -eq $b.owner.namespace -or
    $a.owner.tunnel_generation -eq $b.owner.tunnel_generation -or
    $a.ipv4 -eq $b.ipv4
) {
    throw 'Invalid dual-tunnel ownership'
}

$credentialsA = Read-Lab @('endpoint-credentials', $EndpointA)
$credentialsB = Read-Lab @('endpoint-credentials', $EndpointB)

if ($credentialsA.listen -eq $credentialsB.listen) {
    throw 'Endpoints share a listener'
}

foreach ($c in @($credentialsA, $credentialsB)) {
    if (
        $c.protocol -ne 'socks5' -or
        $c.listen -notmatch '^127\.0\.0\.1:\d+$' -or
        $c.username -notmatch '^[0-9a-f]+$' -or
        $c.password -notmatch '^[0-9a-f]+$'
    ) {
        throw 'Unexpected endpoint configuration'
    }
}

$worker = {
    param($label, $credentials, $expectedIP, $rounds)

    $ErrorActionPreference = 'Continue'

    $curl = Join-Path $env:SystemRoot 'System32\curl.exe'

    # NO_PROXY must not bypass the explicit proxy.
    Remove-Item Env:NO_PROXY -ErrorAction SilentlyContinue

    $port = ($credentials.listen -split ':')[-1]

    $config = @"
proxy = "socks5h://$($credentials.listen)"
proxy-user = "$($credentials.username):$($credentials.password)"
noproxy = ""
"@

    $sources = @('https://api4.ipify.org', 'https://ifconfig.co/ip')

    for ($i = 0; $i -lt $rounds; $i++) {
        $url = $sources[$i % $sources.Count]
        $started = [DateTime]::UtcNow
        $timer = [Diagnostics.Stopwatch]::StartNew()

        # The credentials go through stdin, never curl's arguments; -q skips the user's .curlrc.
        $lines = @(
            $config | & $curl -q `
                --config - `
                --ipv4 `
                --silent `
                --max-time 60 `
                --write-out '\n%{http_code} %{remote_ip} %{remote_port}' `
                $url 2>$null
        )

        $exit = $LASTEXITCODE
        $timer.Stop()

        $result = 'failed'

        if ($exit -eq 0 -and $lines.Count -ge 2) {
            $meta = "$($lines[-1])".Trim() -split '\s+'
            $body = ($lines[0..($lines.Count - 2)] -join "`n").Trim()

            if ($meta.Count -eq 3 -and $meta[0] -eq '200') {
                if ($meta[1] -ne '127.0.0.1' -or $meta[2] -ne $port) {
                    $result = 'unexpected-transport'
                }
                elseif ($body -eq $expectedIP) {
                    $result = 'match'
                }
                else {
                    $result = 'mismatch'
                }
            }
        }

        [PSCustomObject]@{
            Profile  = $label
            Round    = $i + 1
            Source   = $url
            Result   = $result
            Started  = $started
            Ended    = [DateTime]::UtcNow
            Seconds  = [math]::Round($timer.Elapsed.TotalSeconds, 3)
            CurlExit = $exit
        }

        if ($result -in @('mismatch', 'unexpected-transport')) {
            break
        }

        Start-Sleep -Seconds 5
    }
}

$jobs = @()

try {
    $jobs += Start-Job -ScriptBlock $worker -ArgumentList @('A', $credentialsA, $a.ipv4, $Rounds)
    $jobs += Start-Job -ScriptBlock $worker -ArgumentList @('B', $credentialsB, $b.ipv4, $Rounds)

    $results = @()

    while (@($jobs | Where-Object { $_.State -in @('Running', 'NotStarted') }).Count -gt 0) {
        foreach ($job in $jobs) {
            $batch = @(Receive-Job $job)

            $results += $batch
            $batch | Format-Table Profile, Round, Result, Seconds

            if (@($batch | Where-Object { $_.Result -in @('mismatch', 'unexpected-transport') }).Count -gt 0) {
                throw 'Isolation validation failed'
            }
        }

        Start-Sleep -Seconds 1
    }

    foreach ($job in $jobs) {
        $results += @(Receive-Job $job)

        if ($job.State -ne 'Completed') {
            throw 'Validation worker failed'
        }
    }

    # Receive-Job adds PSComputerName, RunspaceId and PSShowComputerName to every row.
    $results | Select-Object Profile, Round, Source, Result, Started, Ended, Seconds, CurlExit |
        Export-Csv -Path $OutFile -NoTypeInformation
    Write-Host "Results: $OutFile"

    $results | Group-Object Profile, Result | Select-Object Name, Count | Format-Table

    if ($results.Count -ne (2 * $Rounds) -or @($results | Where-Object { $_.Result -ne 'match' }).Count -ne 0) {
        throw 'Not all requests matched their reservations'
    }

    # At least one request of A must have run while one of B was running.
    $overlap = $false

    foreach ($ra in @($results | Where-Object Profile -eq 'A')) {
        foreach ($rb in @($results | Where-Object Profile -eq 'B')) {
            if ($ra.Started -lt $rb.Ended -and $rb.Started -lt $ra.Ended) {
                $overlap = $true
            }
        }
    }

    if (-not $overlap) {
        throw 'Requests did not overlap'
    }

    $after = Read-Lab @('list-reservations')

    foreach ($original in @($a, $b)) {
        $current = Read-Hold $after $original.owner.profile_id

        if (
            $current.id -ne $original.id -or
            $current.ipv4 -ne $original.ipv4 -or
            $current.owner.tunnel_generation -ne $original.owner.tunnel_generation -or
            $current.owner.helper_epoch -ne $original.owner.helper_epoch
        ) {
            throw 'Reservation changed during validation'
        }
    }

    Write-Host 'PASS: dual-tunnel public IP validation'
}
finally {
    foreach ($job in $jobs) {
        Stop-Job $job -ErrorAction SilentlyContinue
        Remove-Job $job -Force -ErrorAction SilentlyContinue
    }
}
