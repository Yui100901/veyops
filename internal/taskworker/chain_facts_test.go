package taskworker

import (
	"maps"
	"testing"
)

func TestOperationFactsParsing(t *testing.T) {
	for _, tc := range []struct {
		data string
		want map[string]string
	}{
		{"os=fedora\r\napt-get=available\r\nyum=available\r\n", map[string]string{"OS": "fedora", "PACKAGE_MANAGER": "yum"}},
		{"os=ubuntu\nunknown=available\ndnf=available\n", map[string]string{"OS": "ubuntu"}},
		{"os=host with spaces\nos=x=y\nos=\n", map[string]string{}},
		{"os=custom-os\napk=available\napt-get=available\n", map[string]string{"OS": "custom-os", "PACKAGE_MANAGER": "apt-get"}},
	} {
		f, err := facts(tc.data + "probeComplete=1\n")
		if err != nil || !maps.Equal(f, tc.want) {
			t.Errorf("got %v %v, want %v", f, err, tc.want)
		}
	}
}
