package main

import (
	"bytes"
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
	clusterName            = "cloudlabs"
	registryName           = "cloudlabs-registry"
	registryPort           = "5001"
	istioVersion           = "1.30.2"
	gatewayAPI             = "https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.5.1/experimental-install.yaml"
	defaultServiceRoot     = "default-apps/containers/default-service"
	defaultFrontendProject = "default-frontend"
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
	var output bytes.Buffer
	stream := io.MultiWriter(r.out, &output)
	cmd.Stdout = stream
	cmd.Stderr = stream
	err := cmd.Run()
	if err != nil {
		return output.String(), fmt.Errorf("%s: %w", name, err)
	}
	return output.String(), nil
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
	configFlag := flags.String("config", "", "arquivo de configuração dos projetos")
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
	if args[0] != "up" && args[0] != "deploy" {
		printUsage(stderr)
		return fmt.Errorf("comando desconhecido %q", args[0])
	}

	root, err := findRoot(*rootFlag)
	if err != nil {
		return err
	}
	a.root = root
	if args[0] == "deploy" {
		if flags.NArg() != 1 {
			return errors.New("uso: cloud-labs deploy [--config ARQUIVO] <project>")
		}
		return a.deploy(ctx, flags.Arg(0), *configFlag)
	}
	return a.up(ctx)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Uso: cloud-labs <up|check|down|deploy> [opções]")
	fmt.Fprintln(w, "  up     cria ou atualiza toda a plataforma local")
	fmt.Fprintln(w, "  check  valida as dependências locais")
	fmt.Fprintln(w, "  down   remove o cluster Kind e o registry local")
	fmt.Fprintln(w, "  deploy executa o pipeline de um projeto configurado")
	fmt.Fprintln(w, "\nDeploy: cloud-labs deploy [--root DIRETÓRIO] [--config ARQUIVO] <project>")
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
	required := []string{"platform/kind/cloudlabs.yml", "platform/gateway/values.yml", "platform/storage/seaweedfs.yml", "pipeline/main.go"}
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
