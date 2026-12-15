package gitmetadata

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
)

// BuildFile contains only the relative path and allowlisted facts. Even a
// malicious manifest cannot send arbitrary script bodies or dependencies to a model.
type BuildFile struct {
	Path       string   `json:"path"`
	Kind       string   `json:"kind"`
	Scripts    []string `json:"scripts,omitempty"`
	Frameworks []string `json:"frameworks,omitempty"`
}

var manifestKinds = map[string]string{
	"package.json": "Node.js", "package-lock.json": "npm", "pnpm-lock.yaml": "pnpm",
	"yarn.lock": "yarn", "bun.lock": "bun", "bun.lockb": "bun",
	"Cargo.toml": "Rust", "Cargo.lock": "cargo", "go.mod": "Go", "go.work": "Go",
	"pom.xml": "Maven", "build.gradle": "Gradle", "build.gradle.kts": "Gradle",
	"pyproject.toml": "Python", "requirements.txt": "Python", "uv.lock": "uv", "poetry.lock": "Poetry",
	"Dockerfile": "Docker", "compose.yaml": "Compose", "compose.yml": "Compose",
	"docker-compose.yml": "Compose", "docker-compose.yaml": "Compose", "Makefile": "Make",
	"composer.json": "PHP", "Gemfile": "Ruby", "mix.exs": "Elixir",
	"CMakeLists.txt": "CMake", "pubspec.yaml": "Dart", "Chart.yaml": "Helm",
	"gradlew": "Gradle wrapper", "mvnw": "Maven wrapper", "global.json": ".NET SDK",
}
var buildFilePath = regexp.MustCompile(`^(?:[a-zA-Z0-9_][a-zA-Z0-9._-]{0,63}/){0,8}[a-zA-Z0-9._-]+$`)
var buildPathToken = regexp.MustCompile(`(?i)(?:gh[pousr]_|github_pat_|glpat-|npm_|xox[baprs]-|sk-)[a-z0-9_-]{12,}`)

func buildFileKind(base string) (string, bool) {
	if kind, ok := manifestKinds[base]; ok {
		return kind, true
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".csproj", ".fsproj", ".vbproj", ".sln", ".slnx":
		return ".NET", true
	}
	return "", false
}

func (remote Repository) buildPathAllowed(s string) bool {
	if len(s) > 256 || !buildFilePath.MatchString(s) || buildPathToken.MatchString(s) || remote.Password != "" && strings.Contains(s, remote.Password) {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if slices.Contains([]string{"node_modules", "vendor", "__pycache__", "dist", "target", "build"}, part) {
			return false
		}
	}
	return true
}

func (f *BuildFile) nodeFacts(b []byte) {
	var manifest struct {
		Scripts                       map[string]string
		Dependencies, DevDependencies map[string]string
	}
	if json.Unmarshal(b, &manifest) != nil {
		return
	}
	for _, key := range []string{"build", "test", "start", "start:prod", "dev", "preview", "lint", "typecheck", "check"} {
		if strings.TrimSpace(manifest.Scripts[key]) != "" {
			f.Scripts = append(f.Scripts, key)
		}
	}
	for _, key := range []string{"@nestjs/core", "astro", "express", "fastify", "next", "nuxt", "react", "svelte", "typescript", "vite", "vue"} {
		if manifest.Dependencies[key] != "" || manifest.DevDependencies[key] != "" {
			f.Frameworks = append(f.Frameworks, key)
		}
	}
}

// BuildFiles reads a specific commit without checking out files, following
// symlinks, loading submodules or evaluating build configuration.
func (remote Repository) BuildFiles(ctx context.Context, sha string) ([]BuildFile, error) {
	if _, err := hex.DecodeString(sha); err != nil || len(sha) != 40 && len(sha) != 64 {
		return nil, errors.New("expected a complete commit ID")
	}
	files := []BuildFile{}
	err := remote.read(ctx, sha, sha, 1, "", func(r *git.Repository) error {
		c, err := r.CommitObject(plumbing.NewHash(sha))
		if err != nil {
			return err
		}
		tree, err := c.Tree()
		if err != nil {
			return err
		}
		walk := object.NewTreeWalker(tree, true, nil)
		defer walk.Close()
		scanned := 0
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			p, entry, err := walk.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			scanned += len(p) + 64
			if scanned > 2<<20 {
				return errors.New("metadata tree too large")
			}
			base := path.Base(p)
			kind, ok := buildFileKind(base)
			if !ok || entry.Mode != filemode.Regular && entry.Mode != filemode.Executable || !remote.buildPathAllowed(p) {
				continue
			}
			if len(files) >= 100 {
				return errors.New("too many build files")
			}
			f := BuildFile{Path: p, Kind: kind}
			if base == "package.json" {
				blob, err := r.BlobObject(entry.Hash)
				if err != nil {
					return err
				}
				const maxManifest = 64 << 10
				if blob.Size <= maxManifest {
					reader, err := blob.Reader()
					if err != nil {
						return err
					}
					b, err := io.ReadAll(io.LimitReader(reader, maxManifest+1))
					reader.Close()
					if err != nil {
						return err
					}
					if len(b) <= maxManifest {
						f.nodeFacts(b)
					}
				}
			}
			files = append(files, f)
		}
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}
