package workspace

import "testing"

func TestWindowsTarget(t *testing.T) {
	for _, os := range []string{"Microsoft Windows Server 2022 Datacenter", "Windows_NT", "Windows 11", "WIN32NT", "WindowsServer2025", "Cygwin_NT-10.0", "MINGW64_NT-10.0", " MSYS_NT-10.0 ", "win64", "PowerShell 7"} {
		if !WindowsTarget(os) {
			t.Error(os)
		}
	}
	for _, os := range []string{"", "Ubuntu 22.04", "Linux", "Alpine Linux", "Darwin", "Linux 5.15.167.4-microsoft-standard-WSL2", "windowsill"} {
		if WindowsTarget(os) {
			t.Error(os)
		}
	}
}
