#Requires -Version 7.0
[CmdletBinding()]
param(
    [ValidateSet('linux/amd64', 'linux/arm64')]
    [string]$Platform = 'linux/amd64',
    [string]$Image,
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

if (-not $Image) {
    $Image = "omni-schema:container-smoke-$($Platform.Split('/')[1])"
}
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$suffix = [Guid]::NewGuid().ToString('N').Substring(0, 12)
$container = "omni-smoke-$suffix"
$volume = "omni-smoke-data-$suffix"
$token = [Guid]::NewGuid().ToString('N')
$client = [System.Net.Http.HttpClient]::new()
$client.Timeout = [TimeSpan]::FromSeconds(10)
$containerCreated = $false
$volumeCreated = $false
$baseUrl = ''

function Invoke-Docker {
    & docker @args
    if ($LASTEXITCODE -ne 0) {
        throw "Docker command failed (exit $LASTEXITCODE)."
    }
}

function Assert-Condition([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
}

function Start-Gateway {
    Invoke-Docker run --detach --name $container --pull never --platform $Platform `
        --publish '127.0.0.1::8080' --mount "type=volume,source=$volume,target=/data" `
        --read-only --tmpfs '/tmp:uid=65532,gid=65532,mode=0700,size=16m' `
        --cap-drop ALL --security-opt no-new-privileges:true `
        --env 'OMNI_ENV=production' --env "OMNI_API_TOKEN=$token" --env 'OMNI_DEV_EVENTS=0' $Image | Out-Null
    $script:containerCreated = $true
    $user = Invoke-Docker inspect --format '{{.Config.User}}' $container
    Assert-Condition ($user -eq '65532:65532') "Expected non-root user, got '$user'."
}

function Update-GatewayAddress {
    # Docker may allocate a different ephemeral host port after restart.
    $binding = Invoke-Docker port $container 8080/tcp
    Assert-Condition ($binding -match '^127\.0\.0\.1:\d+$') "Unexpected host binding: $binding"
    $script:baseUrl = "http://$binding"
}

function Wait-Ready {
    $deadline = [DateTime]::UtcNow.AddSeconds(90)
    do {
        $state = Invoke-Docker inspect --format '{{.State.Status}} {{.State.Health.Status}}' $container
        if ($state -eq 'running healthy') {
            Update-GatewayAddress
            return
        }
        if ($state -match '^(exited|dead) ') { throw "Gateway stopped: $state" }
        Start-Sleep -Seconds 1
    } while ([DateTime]::UtcNow -lt $deadline)
    throw "Gateway did not become healthy: $state"
}

function Invoke-Gateway {
    param(
        [string]$Method = 'GET',
        [Parameter(Mandatory)][string]$Path,
        [System.Net.Http.HttpContent]$Content,
        [switch]$Unauthenticated
    )
    $request = [System.Net.Http.HttpRequestMessage]::new([System.Net.Http.HttpMethod]::new($Method), "$baseUrl$Path")
    if (-not $Unauthenticated) {
        $request.Headers.Authorization = [System.Net.Http.Headers.AuthenticationHeaderValue]::new('Bearer', $token)
    }
    if ($null -ne $Content) { $request.Content = $Content }
    try {
        $response = $client.SendAsync($request).GetAwaiter().GetResult()
        try {
            return [pscustomobject]@{
                Status = [int]$response.StatusCode
                Bytes = $response.Content.ReadAsByteArrayAsync().GetAwaiter().GetResult()
                Type = $response.Content.Headers.ContentType.MediaType
            }
        } finally { $response.Dispose() }
    } finally { $request.Dispose() }
}

function New-JsonBody {
    [System.Net.Http.StringContent]::new('{"id":42,"name":"omni"}', [System.Text.Encoding]::UTF8, 'application/json')
}

function Read-Json($Response) {
    $raw = [System.Text.Encoding]::UTF8.GetString($Response.Bytes)
    Assert-Condition ($Response.Status -eq 200) "Expected HTTP 200, got $($Response.Status): $raw"
    $raw | ConvertFrom-Json
}

function Assert-RoundTrip([string]$Format, [string]$Query, [string]$ExpectedMediaType) {
    $encoded = Invoke-Gateway -Method POST -Path "/morph/json/$Format$Query" -Content (New-JsonBody)
    Assert-Condition ($encoded.Status -eq 200 -and $encoded.Bytes.Length -gt 0) "Could not encode $Format (HTTP $($encoded.Status))."
    Assert-Condition ($encoded.Type -eq $ExpectedMediaType) "Unexpected $Format media type: $($encoded.Type)"
    $body = [System.Net.Http.ByteArrayContent]::new($encoded.Bytes)
    $body.Headers.ContentType = [System.Net.Http.Headers.MediaTypeHeaderValue]::new($ExpectedMediaType)
    $decoded = Read-Json (Invoke-Gateway -Method POST -Path "/morph/$Format/json$Query" -Content $body)
    Assert-Condition ($decoded.id -eq 42 -and $decoded.name -eq 'omni') "$Format round trip did not retain the input values."
}

function Assert-RegisteredVersion([string]$Version) {
    $versions = @(Read-Json (Invoke-Gateway -Path '/system/schema?name=smoke-user'))
    $matches = @($versions | Where-Object { $_.version -eq $Version -and $_.active -eq $true })
    Assert-Condition ($matches.Count -eq 1) "Active schema version $Version was not retained."
    Assert-RoundTrip 'protobuf' '?schema=smoke-user&type=User' 'application/protobuf'
}

try {
    if (-not $SkipBuild) {
        Write-Host "Building $Image for $Platform..."
        Invoke-Docker build --platform $Platform --tag $Image --file (Join-Path $root 'Docker/Dockerfile') $root
    }
    $actualPlatform = Invoke-Docker image inspect --format '{{.Os}}/{{.Architecture}}' $Image
    Assert-Condition ($actualPlatform -eq $Platform) "Expected image platform $Platform, got $actualPlatform."
    Invoke-Docker volume create $volume | Out-Null
    $volumeCreated = $true
    Start-Gateway
    Wait-Ready
    $health = Read-Json (Invoke-Gateway -Path '/healthz' -Unauthenticated)
    Assert-Condition ($health.status -eq 'ok') 'Liveness endpoint did not return ok.'
    $ready = Read-Json (Invoke-Gateway -Path '/readyz' -Unauthenticated)
    Assert-Condition ($ready.status -eq 'ready') 'Readiness endpoint did not return ready.'
    $denied = Invoke-Gateway -Method POST -Path '/morph/json/cbor' -Content (New-JsonBody) -Unauthenticated
    Assert-Condition ($denied.Status -eq 401) "Expected unauthenticated conversion to be rejected; got $($denied.Status)."
    Assert-RoundTrip 'cbor' '' 'application/cbor'
    Write-Host 'Startup, health, authentication and CBOR round trip passed.'

    $form = [System.Net.Http.MultipartFormDataContent]::new()
    $form.Add([System.Net.Http.StringContent]::new('smoke-user'), 'name')
    $form.Add([System.Net.Http.StringContent]::new('syntax = "proto3"; message User { int32 id = 1; string name = 2; }'), 'file', 'user.proto')
    $registered = Read-Json (Invoke-Gateway -Method POST -Path '/system/schema' -Content $form)
    Assert-Condition ($registered.status -eq 'registered' -and $registered.version -match '^[0-9a-f]{64}$') 'Schema registration did not return a version.'
    $version = $registered.version
    Assert-RegisteredVersion $version
    Write-Host "Schema registered and used: $version"

    Invoke-Docker restart $container | Out-Null
    Wait-Ready
    Assert-RegisteredVersion $version
    Write-Host 'Schema retained after container restart.'

    Invoke-Docker stop $container | Out-Null
    Invoke-Docker rm $container | Out-Null
    $containerCreated = $false
    Start-Gateway
    Wait-Ready
    Assert-RegisteredVersion $version
    Write-Host "Schema retained and usable after container replacement. PASS ($Platform)."
} catch {
    if ($containerCreated) { & docker logs $container }
    throw
} finally {
    $client.Dispose()
    if ($containerCreated) { Invoke-Docker rm --force $container | Out-Null }
    if ($volumeCreated) { Invoke-Docker volume rm $volume | Out-Null }
}
