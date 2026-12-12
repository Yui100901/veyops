package targetgit

import (
	"bytes"
	"maps"
	"testing"
)

func TestEnvironmentValues(t *testing.T) {
	in := "\ufeff# ignore\r\nexport NAME=first # comment\nNAME=second\nEMPTY=\nMULTI='a\nb'\nHASH=\"#a\\nb\"\nLITERAL=`$(id)`\nBAD-KEY=test\nconstructor=leak\nVeYoPs_ID=override\n"
	got, err := environmentValues([]byte(in))
	want := map[string]string{"NAME": "second", "EMPTY": "", "MULTI": "a\nb", "HASH": "#a\nb", "LITERAL": "$(id)"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatal("unexpected variable names or values", err)
	}
	for _, bad := range [][]byte{{0xff}, {0}, bytes.Repeat([]byte{'a'}, 65537)} {
		if _, err := environmentValues(bad); err == nil {
			t.Fatal("accepted unsafe file")
		}
	}
	for _, bad := range []string{"../.env", "foo/.GIT/env", "/etc/passwd", "C:/file", ".", "foo/", "foo\\.env", "var\nfile"} {
		if _, err := EnvironmentPath(bad); err == nil {
			t.Fatal(bad)
		}
	}
	if normalized, err := EnvironmentPath("./foo/.env"); err != nil || normalized != "foo/.env" {
		t.Fatal("path normalization")
	}
}
