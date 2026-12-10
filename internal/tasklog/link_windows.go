package tasklog

import (
	"golang.org/x/sys/windows"
	"os"
)

func singleLink(root *os.Root, name string, info os.FileInfo) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(current, info) {
		return false
	}
	var attrs windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &attrs)
	return err == nil && attrs.NumberOfLinks == 1
}
