package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type recordedCommand struct {
	name string
	args []string
}

type fakeRunner struct {
	responses []fakeResponse
	commands  []recordedCommand
}

type fakeResponse struct {
	output string
	err    error
}

func (r *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	r.commands = append(r.commands, recordedCommand{name: name, args: append([]string(nil), args...)})
	if len(r.responses) == 0 {
		return "", nil
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response.output, response.err
}

func TestContainsLine(t *testing.T) {
	if !containsLine("other\ncloudlabs\n", "cloudlabs") {
		t.Fatal("expected exact cluster name to be found")
	}
	if containsLine("cloudlabs-old\n", "cloudlabs") {
		t.Fatal("partial cluster name must not match")
	}
}

func TestEnsureRegistryIsIdempotent(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{{output: "true\n"}}}
	a := app{run: runner, out: io.Discard}

	if err := a.ensureRegistry(context.Background()); err != nil {
		t.Fatalf("ensureRegistry returned an error: %v", err)
	}
	if len(runner.commands) != 1 || runner.commands[0].name != "docker" {
		t.Fatalf("unexpected commands: %#v", runner.commands)
	}
}

func TestEnsureRegistryCreatesMissingContainer(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{{err: errors.New("not found")}, {output: "container-id"}}}
	a := app{run: runner, out: io.Discard}

	if err := a.ensureRegistry(context.Background()); err != nil {
		t.Fatalf("ensureRegistry returned an error: %v", err)
	}
	want := []string{"run", "-d", "--restart=always", "-p", "5001:5000", "--name", "cloudlabs-registry", "registry:2"}
	if !reflect.DeepEqual(runner.commands[1].args, want) {
		t.Fatalf("docker args = %#v, want %#v", runner.commands[1].args, want)
	}
}

func TestHelmDoesNotWait(t *testing.T) {
	runner := &fakeRunner{}
	a := app{root: "/repo", run: runner, out: io.Discard}

	if err := a.helm(context.Background(), "traefik", "traefik/traefik", "platform", "platform/traefik/values.yml"); err != nil {
		t.Fatalf("helm returned an error: %v", err)
	}
	for _, arg := range runner.commands[0].args {
		if arg == "--wait" || arg == "--timeout" {
			t.Fatalf("blocking Helm argument found: %s", arg)
		}
	}
}

func TestFindRootFromChildDirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"platform/kind/cloudlabs.yml", "platform/gateway/values.yml", "default-service/Dockerfile"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	child := filepath.Join(root, "bootstrap", "nested")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := os.Chdir(child); err != nil {
		t.Fatal(err)
	}

	got, err := findRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if got != root {
		t.Fatalf("findRoot() = %q, want %q", got, root)
	}
}
