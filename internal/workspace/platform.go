package workspace

import (
	"regexp"
	"strings"
)

const UnsupportedWindows = "执行链工作区需要 Linux /bin/sh。当前目标已识别为 Windows，原生 PowerShell、Windows 路径、归档分发及进程取消尚未支持，请选择已核验的 Linux 执行机。"

// Older installations can have no OS sample. Preserve those registrations
// without interpreting missing metadata as proof of Windows support.
var windowsPlatform = regexp.MustCompile(`(?i)^(?:microsoft[ -]+)?(?:windows(?:[ _-]?(?:nt|server[0-9]*|[0-9]+))?|win32(?:nt)?|win64|winnt|cygwin(?:_nt)?|mingw(?:32|64)?(?:_nt)?|msys(?:_nt)?|powershell)(?:$|[ ._-])`)

func WindowsTarget(value string) bool { return windowsPlatform.MatchString(strings.TrimSpace(value)) }
