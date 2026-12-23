$ErrorActionPreference = "Stop"

$installerArgs = @($args)
$version = $env:SUPERMETRY_VERSION
if ([string]::IsNullOrWhiteSpace($version)) {
    $version = "latest"
}

for ($index = 0; $index -lt $installerArgs.Count; $index++) {
    $argument = $installerArgs[$index]
    if ($argument -eq "--version") {
        if ($index + 1 -ge $installerArgs.Count) {
            throw "install.ps1: --version requires a value"
        }
        $version = $installerArgs[$index + 1]
        $index++
    }
    elseif ($argument -like "--version=*") {
        $version = $argument.Substring("--version=".Length)
    }
}

switch ($env:PROCESSOR_ARCHITECTURE.ToUpperInvariant()) {
    "AMD64" { $arch = "amd64" }
    "ARM64" { $arch = "arm64" }
    default { throw "install.ps1: unsupported architecture: $env:PROCESSOR_ARCHITECTURE" }
}

# Milliseconds to connect and get an answer, and milliseconds a connection may
# stay silent. A stalled connection would otherwise hold the installation for
# minutes. Invoke-WebRequest can limit the silence only from PowerShell 7.4 on.
$answerTimeout = 15000
$stallTimeout = 20000

# Makes one attempt and returns the address after redirects. Without $OutFile it
# asks for the headers only.
function Invoke-Request([string]$Uri, [string]$OutFile) {
    $request = [System.Net.WebRequest]::Create($Uri)
    $request.UserAgent = "supermetry-install"
    if (-not $OutFile) {
        $request.Method = "HEAD"
    }
    $response = $null
    $file = $null
    try {
        $answer = $request.GetResponseAsync()
        if (-not $answer.Wait($answerTimeout)) {
            throw "the server did not answer"
        }
        $response = $answer.Result
        if ($OutFile) {
            $stream = $response.GetResponseStream()
            $file = [System.IO.File]::Create($OutFile)
            $buffer = New-Object byte[] 65536
            while ($true) {
                $read = $stream.ReadAsync($buffer, 0, $buffer.Length)
                if (-not $read.Wait($stallTimeout)) {
                    throw "the server stopped answering"
                }
                if ($read.Result -eq 0) {
                    break
                }
                $file.Write($buffer, 0, $read.Result)
            }
            # Windows PowerShell does not report a connection that ends early.
            if ($response.ContentLength -ge 0 -and $file.Length -ne $response.ContentLength) {
                throw "the connection ended early"
            }
        }
        return $response.ResponseUri.AbsoluteUri
    }
    finally {
        if ($file) {
            $file.Dispose()
        }
        # First, because closing a stalled response would wait for the rest of it.
        $request.Abort()
        if ($response) {
            $response.Dispose()
        }
    }
}

function Invoke-Download([string]$Uri, [string]$OutFile) {
    $attempts = 4
    for ($attempt = 1; ; $attempt++) {
        try {
            return Invoke-Request $Uri $OutFile
        }
        catch {
            $reason = $_.Exception
            while ($reason.InnerException -and $reason -isnot [System.Net.WebException]) {
                $reason = $reason.InnerException
            }
            $status = 0
            if ($reason -is [System.Net.WebException] -and $reason.Response) {
                $status = [int]$reason.Response.StatusCode
            }
            # Another attempt cannot help for a file that does not exist.
            $final = $status -ge 400 -and $status -lt 500 -and $status -ne 408 -and $status -ne 429
            if ($final -or $attempt -ge $attempts) {
                throw "install.ps1: could not download ${Uri}: $($reason.Message)"
            }
            Write-Host "install.ps1: the download did not work; trying again ($attempt of $($attempts - 1))"
            Start-Sleep -Seconds $attempt
        }
    }
}

if ($version -eq "latest") {
    $effectiveUri = Invoke-Download "https://github.com/velixio/supermetry/releases/latest"
    $version = ($effectiveUri.TrimEnd("/") -split "/")[-1] -replace "^v", ""
    $releaseUrl = "https://github.com/velixio/supermetry/releases/latest/download"
}
else {
    $version = $version -replace "^v", ""
    $releaseUrl = "https://github.com/velixio/supermetry/releases/download/v$version"
}

if ($version -notmatch "^[A-Za-z0-9._+-]+$") {
    throw "install.ps1: invalid release version: $version"
}
if (-not [string]::IsNullOrWhiteSpace($env:SUPERMETRY_RELEASE_URL)) {
    $releaseUrl = $env:SUPERMETRY_RELEASE_URL.TrimEnd("/")
}

$archive = "supermetry_${version}_windows_${arch}.zip"
$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("supermetry-install-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tempDir | Out-Null

try {
    $archivePath = Join-Path $tempDir $archive
    $sumsPath = Join-Path $tempDir "SHA256SUMS"
    Invoke-Download "$releaseUrl/$archive" $archivePath | Out-Null
    Invoke-Download "$releaseUrl/SHA256SUMS" $sumsPath | Out-Null

    $escapedArchive = [regex]::Escape($archive)
    $checksumLines = @(Get-Content $sumsPath | Where-Object {
        $_ -match "^([0-9A-Fa-f]{64})\s+\*?$escapedArchive$"
    })
    if ($checksumLines.Count -ne 1) {
        throw "install.ps1: checksum entry for $archive is missing or ambiguous"
    }
    $expectedHash = ($checksumLines[0] -split "\s+")[0]
    $actualHash = (Get-FileHash -Path $archivePath -Algorithm SHA256).Hash
    if ($actualHash -ne $expectedHash) {
        throw "install.ps1: checksum mismatch for $archive"
    }

    Expand-Archive -Path $archivePath -DestinationPath $tempDir -Force
    $executable = Join-Path $tempDir "supermetry.exe"
    if (-not (Test-Path -Path $executable -PathType Leaf)) {
        throw "install.ps1: release archive does not contain supermetry.exe"
    }

    & $executable install @installerArgs
    if ($LASTEXITCODE -ne 0) {
        exit $LASTEXITCODE
    }
}
finally {
    Remove-Item -Path $tempDir -Recurse -Force -ErrorAction SilentlyContinue
}
