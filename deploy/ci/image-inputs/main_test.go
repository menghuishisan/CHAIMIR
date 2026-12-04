package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageInputs(t *testing.T) {
	for _, tc := range []struct {
		name, recipe, ignore, specific, changed string
		link                                    string
		remove, wantChanged                     bool
	}{
		{name: "copied source", changed: "src/value", wantChanged: true},
		{name: "deleted source", changed: "src/value", remove: true, wantChanged: true},
		{name: "unrelated source", changed: "docs/value"},
		{name: "selftest runner", changed: "deploy/ci/build-scan-sign-push/selftest.py", wantChanged: true},
		{name: "selftest dependency lock", changed: "deploy/requirements-render.txt", wantChanged: true},
		{name: "ignored source", ignore: "src/**\n", changed: "src/value"},
		{name: "reincluded source", ignore: "src/**\n!src/value\n", changed: "src/value", wantChanged: true},
		{name: "specific ignore wins", ignore: "src/**\n", specific: "docs/**\n", changed: "src/value", wantChanged: true},
		{name: "root ignore shadowed", specific: "docs/**\n", changed: ".dockerignore"},
		{name: "specific ignore changed", specific: "docs/**\n", changed: "Dockerfile.dockerignore", wantChanged: true},
		{name: "root ignore changed", changed: ".dockerignore", wantChanged: true},
		{name: "git ignored source", changed: "src/untracked", wantChanged: true},
		{name: "json sources", recipe: "COPY [\"src/value\", \"/app/value\"]", changed: "src/value", wantChanged: true},
		{name: "wildcard source", recipe: "COPY src/*.go /app/", changed: "src/new.go", wantChanged: true},
		{name: "variable source", recipe: "COPY ${SOURCE} /app/", changed: "docs/value", wantChanged: true},
		{name: "bind mount", recipe: "RUN --mount=type=bind,source=src,target=/src true", changed: "src/value", wantChanged: true},
		{name: "cache mount", recipe: "RUN --mount=type=cache,target=/src true", changed: "src/value"},
		{name: "stage mount", recipe: "RUN --mount=type=bind,from=context,source=src,target=/src true", changed: "src/value"},
		{name: "stage copy", recipe: "COPY --from=other src/value /app/", changed: "src/value"},
		{name: "inline source", recipe: "COPY <<EOF /app/value\ninline text\nEOF", changed: "src/value"},
		{name: "remote add", recipe: "ADD https://example.invalid/source /app/", changed: "src/value"},
		{name: "local add", recipe: "ADD src/value /app/", changed: "src/value", wantChanged: true},
		{name: "context symlink widens inputs", link: "context/src/link", changed: "context/docs/value", wantChanged: true},
		{name: "external symlink does not widen inputs", link: "outside/link", changed: "context/docs/value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			write := func(name, text string) {
				t.Helper()
				filename := filepath.Join(repo, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filename, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			run := func(args ...string) string {
				t.Helper()
				result, err := git(repo, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(result))
			}
			recipe := tc.recipe
			if recipe == "" {
				recipe = "COPY src/ /app/"
			}
			context := "."
			if tc.link != "" {
				context = "context"
			}
			write(filepath.Join(context, "Dockerfile"), "FROM scratch\n"+recipe+"\n")
			write("manifest.yaml", "fixture\n")
			write(filepath.Join(context, ".dockerignore"), tc.ignore)
			write(".gitignore", "src/untracked\n")
			write(filepath.Join(context, "src/value"), "old\n")
			write(filepath.Join(context, "docs/value"), "old\n")
			if tc.specific != "" {
				write("Dockerfile.dockerignore", tc.specific)
			}
			run("init", "-q")
			run("-c", "core.autocrlf=false", "add", ".")
			if tc.link != "" {
				// Record the link in Git without requiring Windows symlink privileges.
				run("config", "core.symlinks", "false")
				oid := run("hash-object", "-w", "context/docs/value")
				run("update-index", "--add", "--cacheinfo", "120000,"+oid+","+tc.link)
				run("checkout-index", "--", tc.link)
			}
			run("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
			from := run("rev-parse", "HEAD")
			if tc.remove {
				if err := os.Remove(filepath.Join(repo, filepath.FromSlash(tc.changed))); err != nil {
					t.Fatal(err)
				}
			} else {
				write(tc.changed, "new\n")
			}
			comparison, err := compare(repo, from)
			if err != nil {
				t.Fatal(err)
			}
			changed, err := comparison.firstChanged(context, filepath.Join(context, "Dockerfile"), "manifest.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if (changed != "") != tc.wantChanged {
				t.Fatalf("changed=%q, wantChanged=%v", changed, tc.wantChanged)
			}
			if tc.link != "" && tc.wantChanged && changed != tc.changed {
				t.Fatalf("changed=%q, want %q", changed, tc.changed)
			}
		})
	}
}

func TestRepositoryDockerfilesParse(t *testing.T) {
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	err = filepath.WalkDir(filepath.Join(repo, "images"), func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() != "Dockerfile" {
			return nil
		}
		count++
		if _, err := readInputs(name); err != nil {
			t.Error(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no repository Dockerfiles parsed")
	}
}
