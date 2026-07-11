package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	clusterName  = "cloudlabs"
	registryName = "cloudlabs-registry"
	registryPort = "5001"
	istioVersion = "1.30.2"
	gatewayAPI   = "https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.5.1/experimental-install.yaml"
)

type runner interface {
	Run(context.Context, string, ...string) (string, error)
}

type commandRunner struct {
	out io.Writer
}

func (r commandRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	fmt.Fprintf(r.out, "$ %s %s\n", name, strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if len(output) > 0 {
		fmt.Fprint(r.out, string(output))
		if output[len(output)-1] != '\n' {
			fmt.Fprintln(r.out)
		}
	}
	if err != nil {
		return string(output), fmt.Errorf("%s: %w", name, err)
	}
	return string(output), nil
}

type app struct {
	root string
	run  runner
	out  io.Writer
}

type step struct {
	name string
	run  func(context.Context) error
}

func main() {
	if err := execute(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "erro: %v\n", err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("informe um comando")
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	rootFlag := flags.String("root", "", "diretório raiz do repositório")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	switch args[0] {
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	}

	a := app{run: commandRunner{out: stdout}, out: stdout}
	if args[0] == "check" {
		return a.check(ctx)
	}
	if args[0] == "down" {
		return a.down(ctx)
	}
	if args[0] != "up" {
		printUsage(stderr)
		return fmt.Errorf("comando desconhecido %q", args[0])
	}

	root, err := findRoot(*rootFlag)
	if err != nil {
		return err
	}
	a.root = root
	return a.up(ctx)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Uso: cloud-labs <up|check|down> [--root DIRETÓRIO]")
	fmt.Fprintln(w, "  up     cria ou atualiza toda a plataforma local")
	fmt.Fprintln(w, "  check  valida as dependências locais")
	fmt.Fprintln(w, "  down   remove o cluster Kind e o registry local")
}

func findRoot(explicit string) (string, error) {
	if explicit != "" {
		return validateRoot(explicit)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if root, err := validateRoot(dir); err == nil {
			return root, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", errors.New("raiz do cloud-labs não encontrada; execute no repositório ou use --root")
}

func validateRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	required := []string{"platform/kind/cloudlabs.yml", "platform/gateway/values.yml", "default-service/Dockerfile"}
	for _, name := range required {
		if _, err := os.Stat(filepath.Join(abs, name)); err != nil {
			return "", fmt.Errorf("raiz inválida: %s não encontrado", name)
		}
	}
	return abs, nil
}

func (a app) path(parts ...string) string {
	return filepath.Join(append([]string{a.root}, parts...)...)
}

func (a app) runSteps(ctx context.Context, steps []step) error {
	for i, current := range steps {
		fmt.Fprintf(a.out, "\n[%d/%d] %s\n", i+1, len(steps), current.name)
		if err := current.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", current.name, err)
		}
	}
	return nil
}
