$ErrorActionPreference = 'Stop'

$base = if ($env:CINDERLINE_DOWNLOAD_URL) { $env:CINDERLINE_DOWNLOAD_URL } else { 'https://github.com/rodo-software/cinderline-runner/releases/latest/download' }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "Unsupported architecture: $env:PROCESSOR_ARCHITECTURE; expected AMD64 or ARM64" }
}

$file = "cinderline_windows_$arch.zip"

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ([System.Guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path $tmp | Out-Null

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    # The limit is for the answer to begin, so a slow download is not cut off;
    # Windows PowerShell itself gives up on one that stalls for 5 minutes.
    Invoke-WebRequest -UseBasicParsing -TimeoutSec 60 -OutFile (Join-Path $tmp $file) "$base/$file"
    Invoke-WebRequest -UseBasicParsing -TimeoutSec 60 -OutFile (Join-Path $tmp 'checksums.txt') "$base/checksums.txt"

    $expected = $null
    Get-Content (Join-Path $tmp 'checksums.txt') | ForEach-Object {
        $parts = $_ -split '\s+', 3
        if ($parts.Count -ge 2 -and $parts[1] -eq $file) {
            $expected = $parts[0]
        }
    }

    if (-not $expected) {
        throw "checksum: no checksum found for $file in checksums.txt; refusing to install"
    }

    $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $file)).Hash
    if ($actual -ne $expected) {
        # throw, not exit: under irm | iex, exit would close the user's PowerShell
        throw "checksum mismatch for ${file}: refusing to install"
    }

    Expand-Archive -Path (Join-Path $tmp $file) -DestinationPath $tmp

    # cinderline update sets the folder: the one of the binary it replaces.
    $installDir = if ($env:CINDERLINE_INSTALL_DIR) { $env:CINDERLINE_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\cinderline' }
    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $installed = Join-Path $installDir 'cinderline.exe'
    Copy-Item (Join-Path $tmp 'cinderline.exe') "$installed.new" -Force
    # Windows cannot overwrite a running .exe but can rename it, and an
    # update runs this from the one it replaces.
    if (Test-Path $installed) {
        Remove-Item "$installed.old" -Force -ErrorAction SilentlyContinue
        Move-Item $installed "$installed.old" -Force
    }
    Move-Item "$installed.new" $installed

    Write-Output "Installed cinderline to $installed"

    # An update leaves the PATH as it is.
    if ($env:CINDERLINE_INSTALL_DIR) { return }

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ($userPath -split ';' -notcontains $installDir) {
        if (-not $env:CINDERLINE_NO_MODIFY_PATH) {
            $newPath = if ($userPath) { "$($userPath.TrimEnd(';'));$installDir" } else { $installDir }
            [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
            Write-Output "Added $installDir to your user PATH; open a new terminal to use cinderline."
        }
        else {
            Write-Output "Warning: $installDir is not in your PATH."
            Write-Output 'Run this command to add it:'
            Write-Output ""
            Write-Output "  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ';$installDir', 'User')"
        }
    }

    Write-Output ""
    Write-Output "To check the build provenance: gh attestation verify $file --repo rodo-software/cinderline-runner"
    Write-Output "(Download the archive first with: Invoke-WebRequest -UseBasicParsing -OutFile `"$file`" `"$base/$file`")"
}
finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
