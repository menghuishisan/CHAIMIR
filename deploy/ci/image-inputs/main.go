package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

func main() {
	if len(os.Args) < 6 || (len(os.Args)-3)%3 != 0 {
		fmt.Fprintln(os.Stderr, "usage: image-inputs REPO FROM_COMMIT CONTEXT DOCKERFILE MANIFEST [CONTEXT DOCKERFILE MANIFEST ...]")
		os.Exit(2)
	}
	comparison, err := compare(os.Args[1], os.Args[2])
	if err != nil {
		fail(err)
	}
	changes := make([]string, 0, (len(os.Args)-3)/3)
	for i := 3; i < len(os.Args); i += 3 {
		changed, err := comparison.firstChanged(os.Args[i], os.Args[i+1], os.Args[i+2])
		if err != nil {
			fail(err)
		}
		changes = append(changes, changed)
	}
	if err := json.NewEncoder(os.Stdout).Encode(changes); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

type comparison struct {
	repo, from string
	changed    []string
	symlinks   []string
	loadedTree bool
}

func compare(repo, from string) (*comparison, error) {
	changed, err := git(repo, "diff", "--name-only", "--no-renames", "--ignore-submodules=none", "-z", from, "--")
	if err != nil {
		return nil, err
	}
	// Git ignore rules do not control Docker's context.
	untracked, err := git(repo, "ls-files", "--others", "-z")
	if err != nil {
		return nil, err
	}
	names := strings.Split(strings.TrimSuffix(string(append(changed, untracked...)), "\x00"), "\x00")
	return &comparison{repo: repo, from: from, changed: names}, nil
}

func (c *comparison) firstChanged(context, recipe, manifest string) (string, error) {
	context, err := relative(c.repo, context)
	if err != nil {
		return "", err
	}
	recipePath, err := relative(c.repo, recipe)
	if err != nil {
		return "", err
	}
	manifestPath, err := relative(c.repo, manifest)
	if err != nil {
		return "", err
	}
	ignorePath := path.Join(context, ".dockerignore")
	specific := recipePath + ".dockerignore"
	if _, err := os.Stat(filepath.Join(c.repo, filepath.FromSlash(specific))); err == nil {
		ignorePath = specific
	} else if !os.IsNotExist(err) {
		return "", err
	}
	var candidates []string
	for _, name := range c.changed {
		if name == "" {
			continue
		}
		switch name {
		case manifestPath, recipePath, ignorePath, specific,
			"images/lib/ImageMetadata.psm1", "deploy/ci/trivy.env", "deploy/ci/trivy.yaml", "deploy/requirements-render.txt":
			return name, nil
		}
		if within(name, "deploy/ci/image-inputs") || within(name, "deploy/ci/build-scan-sign-push") || within(name, "deploy/ci/setup-image-signing") {
			return name, nil
		}
		if within(name, context) {
			candidates = append(candidates, name)
		}
	}

	if len(candidates) == 0 {
		return "", nil
	}
	inputs, err := readInputs(filepath.Join(c.repo, filepath.FromSlash(recipePath)))
	if err != nil || len(inputs) == 0 {
		return "", err
	}
	ignore, err := readIgnore(filepath.Join(c.repo, filepath.FromSlash(ignorePath)))
	if err != nil {
		return "", err
	}
	hasSymlink, err := c.contextHasSymlink(context)
	if err != nil {
		return "", err
	}
	for _, name := range candidates {
		local := name
		if context != "." {
			local = strings.TrimPrefix(name, context+"/")
		}
		ignored, err := ignore.MatchesOrParentMatches(local)
		if err != nil {
			return "", err
		}
		if ignored {
			continue
		}
		if hasSymlink {
			return name, nil
		}
		for _, input := range inputs {
			if within(local, input) || within(input, local) {
				return name, nil
			}
		}
	}
	return "", nil
}

// A copied symlink can make other paths in the context relevant.
func (c *comparison) contextHasSymlink(context string) (bool, error) {
	if !c.loadedTree {
		for _, commit := range []string{c.from, "HEAD"} {
			tree, err := git(c.repo, "ls-tree", "-r", "-z", commit)
			if err != nil {
				return false, err
			}
			for _, row := range strings.Split(string(tree), "\x00") {
				if _, name, ok := strings.Cut(row, "\t"); ok && strings.HasPrefix(row, "120000 ") {
					c.symlinks = append(c.symlinks, name)
				}
			}
		}
		for _, name := range c.changed {
			info, err := os.Lstat(filepath.Join(c.repo, filepath.FromSlash(name)))
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				c.symlinks = append(c.symlinks, name)
			}
		}
		c.loadedTree = true
	}
	for _, name := range c.symlinks {
		if within(name, context) || within(context, name) {
			return true, nil
		}
	}
	return false, nil
}

func readInputs(recipe string) ([]string, error) {
	f, err := os.Open(recipe)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	parsed, err := parser.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", recipe, err)
	}
	stages, _, err := instructions.Parse(parsed.AST, nil)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", recipe, err)
	}
	var inputs []string
	for _, stage := range stages {
		for _, instruction := range stage.Commands {
			switch c := instruction.(type) {
			case *instructions.CopyCommand:
				if c.From == "" {
					inputs = append(inputs, c.SourcePaths...)
				}
			case *instructions.AddCommand:
				for _, source := range c.SourcePaths {
					if !strings.HasPrefix(source, "https://") && !strings.HasPrefix(source, "http://") {
						inputs = append(inputs, source)
					}
				}
			case *instructions.RunCommand:
				if err := c.Expand(func(value string) (string, error) { return value, nil }); err != nil {
					// Unresolved mount variables may select the local context.
					inputs = append(inputs, ".")
					continue
				}
				for _, mount := range instructions.GetMounts(c) {
					if strings.Contains(mount.From, "$") {
						inputs = append(inputs, ".")
					} else if mount.Type == instructions.MountTypeBind && mount.From == "" {
						inputs = append(inputs, mount.Source)
					}
				}
			case *instructions.OnbuildCommand:
				// Dockerfile triggers can consume the current checkout when this stage is used as a base.
				inputs = append(inputs, ".")
			}
		}
	}
	for i, input := range inputs {
		if strings.ContainsAny(input, "$\\") {
			inputs[i] = "."
			continue
		}
		// Watch the literal parent of a wildcard, including changes that remove its last match.
		if wildcard := strings.IndexAny(input, "*?["); wildcard >= 0 {
			input = path.Dir(input[:wildcard] + "_")
		}
		input = strings.TrimPrefix(path.Clean("/"+input), "/")
		if input == "" {
			input = "."
		}
		inputs[i] = input
	}
	return inputs, nil
}

func readIgnore(filename string) (*patternmatcher.PatternMatcher, error) {
	f, err := os.Open(filename)
	if os.IsNotExist(err) {
		return patternmatcher.New(nil)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	patterns, err := ignorefile.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return patternmatcher.New(patterns)
}

func relative(repo, file string) (string, error) {
	if !filepath.IsAbs(file) {
		file = filepath.Join(repo, file)
	}
	name, err := filepath.Rel(repo, file)
	if err != nil || !filepath.IsLocal(name) {
		return "", fmt.Errorf("image build path is outside repository: %s", file)
	}
	return filepath.ToSlash(name), nil
}

func within(name, scope string) bool {
	return scope == "." || name == scope || strings.HasPrefix(name, scope+"/")
}

func git(repo string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return data, nil
}
