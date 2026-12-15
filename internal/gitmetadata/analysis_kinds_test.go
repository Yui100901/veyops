package gitmetadata

import "testing"

func TestBuildFileKind(t *testing.T) {
	for base, want := range map[string]string{"orders.csproj": ".NET", "Demo.SLN": ".NET", "pubspec.yaml": "Dart", "Chart.yaml": "Helm", "CMakeLists.txt": "CMake", "gradlew": "Gradle wrapper", "mix.exs": "Elixir", "private.csproj.env": "", "secrets.json": "", "deploy.sh": ""} {
		if kind, ok := buildFileKind(base); kind != want || ok != (want != "") {
			t.Errorf("%s: %s %v", base, kind, ok)
		}
	}
}
