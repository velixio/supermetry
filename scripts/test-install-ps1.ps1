# Tests deploy/install.ps1 with the PowerShell that runs this file. Needs Windows,
# Go and Python. CI runs it with Windows PowerShell 5.1 and with PowerShell 7.
$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$installer = Join-Path $repoRoot "deploy\install.ps1"
$shell = (Get-Process -Id $PID).Path
$testRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("install-ps1-test-" + [guid]::NewGuid())
$server = $null
$dnsRule = $null
$savedTemp = $env:TEMP
$savedTmp = $env:TMP

function Assert($Condition, [string]$Message) {
    if (-not $Condition) {
        throw "FAIL: $Message"
    }
}

# Runs an install script in a new process, like a user does.
function Invoke-Installer([string]$Script, [string]$Url, [string]$Version = "1.2.3", [int]$ExitCode = 0) {
    $env:SUPERMETRY_VERSION = $Version
    $env:SUPERMETRY_RELEASE_URL = $Url
    $env:TEST_EXIT_CODE = $ExitCode
    $outFile = Join-Path $testRoot "stdout.txt"
    $errFile = Join-Path $testRoot "stderr.txt"
    $watch = [System.Diagnostics.Stopwatch]::StartNew()
    Write-Host -NoNewline "$($Url -replace '^.*/') (program exits with $ExitCode)"
    $process = Start-Process -FilePath $shell -Wait -PassThru -NoNewWindow `
        -ArgumentList "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", "`"$Script`"", "--yes" `
        -RedirectStandardOutput $outFile -RedirectStandardError $errFile
    $seconds = $watch.Elapsed.TotalSeconds
    Write-Host (": ended with {0} after {1:N1} seconds" -f $process.ExitCode, $seconds)
    return [pscustomobject]@{
        Status  = $process.ExitCode
        Seconds = $seconds
        Output  = [System.IO.File]::ReadAllText($outFile) + [System.IO.File]::ReadAllText($errFile)
    }
}

function Get-Requests([string]$Pattern) {
    return @(Get-Content (Join-Path $testRoot "server.log") | Where-Object { $_ -match $Pattern }).Count
}

try {
    New-Item -ItemType Directory -Path $testRoot | Out-Null
    Write-Host "PowerShell $($PSVersionTable.PSVersion)"

    $tokens = $null
    $parseErrors = $null
    [System.Management.Automation.Language.Parser]::ParseFile($installer, [ref]$tokens, [ref]$parseErrors) | Out-Null
    Assert ($parseErrors.Count -eq 0) "install.ps1 does not parse: $parseErrors"

    # A stand-in for the release: it prints its arguments and exits as told.
    $source = Join-Path $testRoot "main.go"
    Set-Content -Path $source -Encoding Ascii -Value @'
package main

import (
	"fmt"
	"os"
	"strconv"
)

func main() {
	fmt.Println("ran with", os.Args[1:])
	code, _ := strconv.Atoi(os.Getenv("TEST_EXIT_CODE"))
	os.Exit(code)
}
'@
    $binary = Join-Path $testRoot "supermetry.exe"
    & go build -o $binary $source
    Assert ($LASTEXITCODE -eq 0) "the test program did not build"
    $archive = Join-Path $testRoot "release.zip"
    Compress-Archive -Path $binary -DestinationPath $archive

    $portsFile = Join-Path $testRoot "ports"
    $logFile = Join-Path $testRoot "server.log"
    New-Item -ItemType File -Path $logFile | Out-Null
    $server = Start-Process -FilePath "python" -PassThru -NoNewWindow `
        -ArgumentList "`"$(Join-Path $PSScriptRoot 'install-test-server.py')`"", "`"$archive`"", "`"$portsFile`"", "`"$logFile`""
    $waited = 0
    while (-not (Test-Path $portsFile) -or (Get-Item $portsFile).Length -eq 0) {
        Assert ($waited -lt 150 -and -not $server.HasExited) "the test server did not start"
        Start-Sleep -Milliseconds 200
        $waited++
    }
    $port = ((Get-Content $portsFile) -split " ")[0]
    $base = "http://127.0.0.1:$port"

    # Short waits, so that the test does not take minutes.
    $quick = Join-Path $testRoot "install.ps1"
    $text = [System.IO.File]::ReadAllText($installer)
    foreach ($wait in '$answerTimeout = 15000', '$stallTimeout = 20000') {
        Assert ($text.Contains($wait)) "install.ps1 has no line $wait"
        $text = $text.Replace($wait, ($wait -replace "\d+$", "2000"))
    }
    [System.IO.File]::WriteAllText($quick, $text)

    # The installer must leave nothing behind here.
    $downloads = Join-Path $testRoot "temp"
    New-Item -ItemType Directory -Path $downloads | Out-Null
    $env:TEMP = $downloads
    $env:TMP = $downloads

    $run = Invoke-Installer $quick "$base/good"
    Assert ($run.Status -eq 0) "good: exit $($run.Status): $($run.Output)"
    Assert ($run.Output.Contains("ran with [install --yes]")) "good: unexpected output: $($run.Output)"
    Assert (-not $run.Output.Contains("trying again")) "good: tried again: $($run.Output)"

    $run = Invoke-Installer $quick "$base/good" -ExitCode 7
    Assert ($run.Status -eq 7) "exit status 7 of the installer was reported as $($run.Status): $($run.Output)"

    foreach ($mode in "silent", "halfway", "short", "busy") {
        $run = Invoke-Installer $quick "$base/$mode"
        Assert ($run.Status -eq 0) "${mode}: exit $($run.Status): $($run.Output)"
        Assert ($run.Output.Contains("trying again (1 of 3)")) "${mode}: did not try again: $($run.Output)"
        Assert ($run.Output.Contains("ran with [install --yes]")) "${mode}: unexpected output: $($run.Output)"
        Assert ($run.Seconds -lt 40) "${mode}: took $($run.Seconds) seconds"
        Assert ((Get-Requests "^GET /$mode/supermetry_") -eq 2) "${mode}: expected two requests for the archive"
    }

    $run = Invoke-Installer $quick "$base/dead"
    Assert ($run.Status -ne 0) "dead: succeeded: $($run.Output)"
    Assert ($run.Output.Contains("trying again (3 of 3)")) "dead: gave up too early: $($run.Output)"
    Assert ((Get-Requests "^GET /dead/supermetry_") -eq 4) "dead: expected four requests"

    $run = Invoke-Installer $quick "$base/missing"
    Assert ($run.Status -ne 0) "missing: succeeded: $($run.Output)"
    Assert ((Get-Requests "^GET /missing/") -eq 1) "missing: expected exactly one request"

    $run = Invoke-Installer $quick "$base/badsum"
    Assert ($run.Status -ne 0) "badsum: succeeded: $($run.Output)"
    Assert (-not $run.Output.Contains("ran with")) "badsum: ran a file with a wrong checksum: $($run.Output)"
    # The console width can break the message over two lines.
    Assert (($run.Output -replace "\s+", " ").Contains("checksum mismatch")) "badsum: unexpected output: $($run.Output)"

    # A network that swallows every packet, first after and then before the name
    # is known. 192.0.2.1 is reserved for examples: nobody answers there. The
    # rule sends only names under one unused ending to it, and needs CI's rights.
    $cases = @("http://192.0.2.1/lost")
    if ($env:CI) {
        $dnsRule = Add-DnsClientNrptRule -Namespace ".install-ps1-test.invalid" -NameServers "192.0.2.1" -PassThru
        $cases += "http://lost.install-ps1-test.invalid/lost-name"
    }
    foreach ($url in $cases) {
        $run = Invoke-Installer $quick $url
        Assert ($run.Status -ne 0) "${url}: succeeded: $($run.Output)"
        Assert ($run.Output.Contains("trying again (3 of 3)")) "${url}: gave up too early: $($run.Output)"
        # PowerShell 7 colors the message and breaks it over lines with a bar.
        $message = $run.Output -replace "\x1b\[[\d;]*m", "" -replace "[\s|]+", " "
        Assert ($message.Contains("the server did not answer")) "${url}: unexpected output: $($run.Output)"
        # Four attempts of 2 seconds and pauses of 6 seconds.
        Assert ($run.Seconds -lt 30) "${url}: took $($run.Seconds) seconds"
    }

    # The unchanged script, with the latest version as GitHub reports it.
    $run = Invoke-Installer $installer "$base/latest-good" -Version "latest"
    Assert ($run.Status -eq 0) "latest: exit $($run.Status): $($run.Output)"
    Assert ((Get-Requests "^GET /latest-good/supermetry_\d+\.\d+\.\d+_windows_") -eq 1) "latest: did not ask for a released version"

    $left = @(Get-ChildItem -Path $downloads -Filter "supermetry-install-*")
    Assert ($left.Count -eq 0) "temporary downloads were left behind: $left"
    Write-Host "install.ps1 tests passed"
}
finally {
    if ($dnsRule) {
        Remove-DnsClientNrptRule -Name $dnsRule.Name -Force
    }
    $env:TEMP = $savedTemp
    $env:TMP = $savedTmp
    if ($server -and -not $server.HasExited) {
        $server.Kill()
        $server.WaitForExit()
    }
    Remove-Item -Path $testRoot -Recurse -Force -ErrorAction SilentlyContinue
}
