# Installs Open Machine on Windows for the account that runs it:
#
#   $env:OM_KEY = 'omkey_...'; irm https://openmachine.app/install.ps1 | iex
#
# Without OM_KEY it only installs. Cloud serves this file with the release it
# verified written into the quoted values below: nothing the download storage
# holds is run unless it matches. iex runs this text in the caller's scope, so
# all of it is one function, called on the last line: a truncated download runs
# nothing and leaves no variables behind.

function Install-OpenMachine {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Windows PowerShell downloads slowly while it draws progress

    $version = '@VERSION@'
    $channel = '@CHANNEL@'
    $downloads = '@DOWNLOADS@'
    $server = '@SERVER@'
    $sha256 = '@SHA256@'
    # The installer keeps Cloud's server, channel and download storage, so a staging install follows staging.
    $settings = "/SERVER=$server /CHANNEL=$channel /DOWNLOADS=$downloads"

    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    $dir = (New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) "openmachine-$([IO.Path]::GetRandomFileName())")).FullName
    $code = 1
    try {
        $setup = Join-Path $dir 'OpenMachine-Setup.exe'
        Invoke-WebRequest -UseBasicParsing -Uri "$downloads/$version/OpenMachine-Setup.exe" -OutFile $setup
        if ((Get-FileHash -Algorithm SHA256 -LiteralPath $setup).Hash -ne $sha256) {
            throw [IO.InvalidDataException]'The downloaded installer does not match the release; nothing was installed.'
        }
        $result = Join-Path $dir 'result.txt'
        # A declined administrator prompt throws here.
        $code = (Start-Process -FilePath $setup -ArgumentList "/S /NS /R /RESULT=$result $settings" -Verb RunAs -Wait -PassThru).ExitCode
        if ($code -ne 0) {
            if (Test-Path -LiteralPath $result) {
                [Console]::Error.WriteLine((Get-Content -LiteralPath $result -TotalCount 1))
            } else {
                [Console]::Error.WriteLine("install.ps1: the installer stopped with exit code $code.")
            }
        } elseif ($env:OM_KEY) {
            # The key goes to om in a file only this account can read, never on a command line.
            $key = Join-Path $dir 'key'
            New-Item -ItemType File -Path $key | Out-Null
            $acl = New-Object Security.AccessControl.FileSecurity
            $acl.SetAccessRuleProtection($true, $false)
            $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule([Security.Principal.WindowsIdentity]::GetCurrent().User, 'FullControl', 'Allow')))
            Set-Acl -LiteralPath $key -AclObject $acl
            [IO.File]::WriteAllText($key, $env:OM_KEY) # UTF-8 without a BOM
            & "$env:ProgramFiles\OpenMachine\om.exe" up -key-file $key
            $code = $LASTEXITCODE
        }
    } catch {
        $code = 1
        # The mismatch's line is printed as it is; any other failure says it is this script's.
        $line = $_.Exception.Message
        if ($_.Exception -isnot [IO.InvalidDataException]) { $line = "install.ps1: $line" }
        [Console]::Error.WriteLine($line)
    } finally {
        Remove-Item -LiteralPath $dir -Recurse -Force
    }
    $global:LASTEXITCODE = $code
    # exit would close the window of a person who runs this through iex, so only a run of this file, as with
    # powershell -File install.ps1, exits with the code.
    if ($MyInvocation.ScriptName) { exit $code }
}

Install-OpenMachine
