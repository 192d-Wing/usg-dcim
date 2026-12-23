#Requires -PSEdition Core
[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [string]$SiteCode,

    # A local administrator (docs/DEPLOYMENT.md, "First administrator").
    # PowerShell prompts for either value when it is not passed.
    [Parameter(Mandatory)]
    [string]$AdminEmail,
    [Parameter(Mandatory)]
    [SecureString]$AdminPassword,
    [int]         $LocalPort     = 18000
)
$ErrorActionPreference = 'Stop'

# Kind doesn't expose NodePorts to the Windows host — use port-forward.
Write-Host "Starting kubectl port-forward on localhost:$LocalPort..."
$pf = Start-Process -FilePath 'kubectl' `
    -ArgumentList "port-forward svc/api $LocalPort`:8000 -n dcim" `
    -PassThru -NoNewWindow
Start-Sleep -Seconds 3

$base = "http://localhost:$LocalPort/api/v1"

try {
    # Authenticate
    Write-Host "Authenticating as $AdminEmail..."
    $plainPw = [System.Net.NetworkCredential]::new('', $AdminPassword).Password
    $loginResp = Invoke-RestMethod -Method Post -Uri "$base/auth/login" `
        -ContentType 'application/json' `
        -Body (@{ email = $AdminEmail; password = $plainPw } | ConvertTo-Json)
    $token = $loginResp.access_token
    if (-not $token) { throw "Login failed — check admin credentials." }
    $headers = @{ Authorization = "Bearer $token"; Accept = 'application/json' }

    # Look up site
    Write-Host "Looking up site: $SiteCode"
    $resp = Invoke-RestMethod -Uri "$base/inventory/sites?q=$SiteCode" -Headers $headers
    $site = $resp.items | Where-Object { $_.code -eq $SiteCode } | Select-Object -First 1
    if (-not $site) {
        throw "Site '$SiteCode' not found. Create it in DCIM first."
    }
    $siteId = $site.id
    Write-Host "Found site: $siteId"

    # Enroll collector
    Write-Host "Enrolling collector at $SiteCode..."
    $enroll = Invoke-RestMethod -Method Post -Uri "$base/collectors/enroll" `
        -Headers $headers -ContentType 'application/json' `
        -Body (@{
            site_id      = $siteId
            name         = "collector-$SiteCode"
            capabilities = @('snmp', 'redfish', 'modbus')
        } | ConvertTo-Json)

    $collectorId = $enroll.collector_id
    if (-not $collectorId) { throw "Enrollment response has no collector_id." }

    # This collector also runs the site's DNS agent. The enrollment token
    # cannot fetch DNS configuration, so it needs an API token.
    Write-Host "Creating an API token for the collector..."
    $issued = Invoke-RestMethod -Method Post -Uri "$base/auth/tokens" `
        -Headers $headers -ContentType 'application/json' `
        -Body (@{
            name             = "collector-$SiteCode"
            permission_codes = @('collectors:ingest:write', 'dns:servers:bundle', 'dns:servers:update')
        } | ConvertTo-Json)
    $apiToken = $issued.plaintext
    if (-not $apiToken) { throw "Token response has no plaintext token." }

    Write-Host ""
    Write-Host "Enrollment successful!"
    Write-Host ""
    Write-Host "  COLLECTOR_ID: $collectorId"
    Write-Host "  SITE_ID:      $siteId"
    Write-Host "  API_TOKEN:    $apiToken"
    Write-Host ""
    Write-Host "The token is shown only once. Save it as deploy/docker/site-dns/token,"
    Write-Host "and put the IDs in the site's configmaps.yaml. See deploy/k8s/README.md."
    Write-Host ""

} finally {
    Stop-Process -Id $pf.Id -Force -ErrorAction SilentlyContinue
    Write-Host "Port-forward closed."
}
