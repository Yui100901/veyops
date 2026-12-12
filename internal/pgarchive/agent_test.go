package pgarchive

import (
	"os"
	"strings"
	"testing"
)

func TestRemoteHelperParity(t *testing.T) {
	raw, err := os.ReadFile("../../apps/api/src/modules/service-protection/postgres-protection-agent.ts")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(raw), "String.raw\x60")
	script, _, closed := strings.Cut(body, "\x60")
	script = strings.Replace(script, "json.loads(os.environ.pop(\"VEYOPS_PG_REQUEST\"))", "json.load(sys.stdin)", 1)
	if !ok || !closed || strings.TrimSpace(script) != strings.TrimSpace(agent) {
		t.Fatal("remote PostgreSQL helpers diverged")
	}
}
