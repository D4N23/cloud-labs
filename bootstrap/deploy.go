package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const defaultProjectsConfig = "deploy/projects.json"

var lookPath = exec.LookPath

type projectsConfig struct {
	Projects map[string]projectConfig `json:"projects"`
}

type projectConfig struct {
	Path   string       `json:"path"`
	Git    gitConfig    `json:"git"`
	Deploy deployConfig `json:"deploy"`
}

type gitConfig struct {
	DeployBranch string `json:"deployBranch"`
}

type deployConfig struct {
	Type       string `json:"type"`
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
	Container  string `json:"container"`
	Image      string `json:"image"`
	Dockerfile string `json:"dockerfile,omitempty"`
}

type deployment struct {
	name        string
	config      projectConfig
	projectPath string
	repository  string
	projectRel  string
	commit      string
	tag         string
	image       string
	tempRoot    string
	worktree    string
	added       bool
}

func (a app) deploy(ctx context.Context, projectName, configPath string) (returnErr error) {
	if err := validateDeployDependencies(); err != nil {
		return err
	}

	current, err := a.loadDeployment(ctx, projectName, configPath)
	if err != nil {
		return err
	}

	fmt.Fprintln(a.out, "Cloud Labs Deploy")
	fmt.Fprintf(a.out, "\nProject: %s\nPath: %s\nBranch: %s\nType: %s\nCommit: %s\n",
		current.name,
		current.projectPath,
		current.config.Git.DeployBranch,
		current.config.Deploy.Type,
		current.tag,
	)

	defer func() {
		if err := a.cleanupWorktree(context.Background(), current); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("cleanup do worktree: %w", err))
		}
	}()

	steps := []step{
		{"Criando Git worktree isolado", func(ctx context.Context) error { return a.createWorktree(ctx, current) }},
		{"Buildando imagem com Dagger", func(ctx context.Context) error { return a.runDagger(ctx, current) }},
		{"Publicando imagem no registry local", func(ctx context.Context) error { return a.publishImage(ctx, current) }},
		{"Atualizando Deployment Kubernetes", func(ctx context.Context) error { return a.updateDeployment(ctx, current) }},
		{"Validando rollout", func(ctx context.Context) error { return a.validateRollout(ctx, current) }},
	}
	if err := a.runSteps(ctx, steps); err != nil {
		return err
	}

	if err := a.cleanupWorktree(ctx, current); err != nil {
		return fmt.Errorf("cleanup do worktree: %w", err)
	}

	fmt.Fprintf(a.out, "\nDeploy concluído.\nImagem: %s\n", current.image)
	return nil
}

func validateDeployDependencies() error {
	for _, dependency := range []string{"docker", "git", "dagger", "kubectl"} {
		if _, err := lookPath(dependency); err != nil {
			return fmt.Errorf("dependência %q não encontrada no PATH", dependency)
		}
	}
	return nil
}

func (a app) loadDeployment(ctx context.Context, projectName, configPath string) (*deployment, error) {
	if configPath == "" {
		configPath = a.path(filepath.FromSlash(defaultProjectsConfig))
	} else if !filepath.IsAbs(configPath) {
		configPath = a.path(configPath)
	}

	config, err := readProjectsConfig(configPath)
	if err != nil {
		return nil, err
	}
	project, found := config.Projects[projectName]
	if !found {
		return nil, fmt.Errorf("projeto %q não encontrado em %s", projectName, configPath)
	}
	if err := validateProject(projectName, project); err != nil {
		return nil, err
	}

	projectPath, err := resolveProjectPath(filepath.Dir(configPath), project.Path)
	if err != nil {
		return nil, err
	}
	repositoryOutput, err := a.run.Run(ctx, "git", "-C", projectPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%s não é um repositório Git: %w", projectPath, err)
	}
	repository := strings.TrimSpace(repositoryOutput)
	projectRel, err := filepath.Rel(repository, projectPath)
	if err != nil || projectRel == ".." || strings.HasPrefix(projectRel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("projeto %s não pertence ao repositório %s", projectPath, repository)
	}

	commitOutput, err := a.run.Run(ctx, "git", "-C", repository, "rev-parse", "--verify", project.Git.DeployBranch+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("branch de deploy %q não encontrada: %w", project.Git.DeployBranch, err)
	}
	commit := strings.TrimSpace(commitOutput)
	if len(commit) < 7 {
		return nil, fmt.Errorf("SHA inválido retornado pelo Git: %q", commit)
	}
	tag := commit[:7]

	return &deployment{
		name:        projectName,
		config:      project,
		projectPath: projectPath,
		repository:  repository,
		projectRel:  projectRel,
		commit:      commit,
		tag:         tag,
		image:       project.Deploy.Image + ":" + tag,
	}, nil
}

func readProjectsConfig(path string) (projectsConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return projectsConfig{}, fmt.Errorf("abrir configuração %s: %w", path, err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var config projectsConfig
	if err := decoder.Decode(&config); err != nil {
		return projectsConfig{}, fmt.Errorf("ler configuração %s: %w", path, err)
	}
	if len(config.Projects) == 0 {
		return projectsConfig{}, fmt.Errorf("nenhum projeto configurado em %s", path)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return projectsConfig{}, fmt.Errorf("ler configuração %s: %w", path, err)
	}
	return config, nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("conteúdo adicional após o documento JSON")
		}
		return err
	}
	return nil
}

func validateProject(name string, project projectConfig) error {
	if project.Path == "" || project.Git.DeployBranch == "" {
		return fmt.Errorf("projeto %q deve definir path e git.deployBranch", name)
	}
	if project.Deploy.Type != "container" {
		return fmt.Errorf("projeto %q usa deploy.type %q; o MVP suporta apenas container", name, project.Deploy.Type)
	}
	if project.Deploy.Namespace == "" || project.Deploy.Deployment == "" || project.Deploy.Container == "" || project.Deploy.Image == "" {
		return fmt.Errorf("projeto %q deve definir namespace, deployment, container e image", name)
	}
	if !strings.HasPrefix(project.Deploy.Image, "localhost:"+registryPort+"/") {
		return fmt.Errorf("imagem %q deve usar o registry local localhost:%s", project.Deploy.Image, registryPort)
	}
	return nil
}

func resolveProjectPath(base, configured string) (string, error) {
	if configured == "~" || strings.HasPrefix(configured, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		configured = filepath.Join(home, strings.TrimPrefix(configured, "~/"))
	}
	if !filepath.IsAbs(configured) {
		configured = filepath.Join(base, configured)
	}
	path, err := filepath.Abs(configured)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("acessar projeto %s: %w", path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path do projeto não é um diretório: %s", path)
	}
	return path, nil
}

func (a app) createWorktree(ctx context.Context, current *deployment) error {
	tempRoot, err := os.MkdirTemp("", "cloud-labs-"+safeName(current.name)+"-")
	if err != nil {
		return err
	}
	current.tempRoot = tempRoot
	current.worktree = filepath.Join(tempRoot, "worktree")
	if _, err := a.run.Run(ctx, "git", "-C", current.repository, "worktree", "add", "--detach", current.worktree, current.commit); err != nil {
		return err
	}
	current.added = true
	return nil
}

func (a app) runDagger(ctx context.Context, current *deployment) error {
	contextPath := filepath.Join(current.worktree, current.projectRel)
	imageArchive := filepath.Join(current.tempRoot, "image.tar")
	dockerfile := current.config.Deploy.Dockerfile
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	_, err := a.run.Run(ctx,
		"dagger", "--progress=plain", "call",
		"-m", a.path("pipeline"),
		"-o", imageArchive,
		"build",
		"--source", contextPath,
		"--dockerfile", dockerfile,
	)
	if err != nil {
		return err
	}
	loadOutput, err := a.run.Run(ctx, "docker", "load", "--input", imageArchive)
	if err != nil {
		return err
	}
	loadedImage, err := loadedImageReference(loadOutput)
	if err != nil {
		return err
	}
	_, err = a.run.Run(ctx, "docker", "tag", loadedImage, current.image)
	return err
}

func (a app) publishImage(ctx context.Context, current *deployment) error {
	_, err := a.run.Run(ctx, "docker", "push", current.image)
	return err
}

func (a app) updateDeployment(ctx context.Context, current *deployment) error {
	resource := "deployment/" + current.config.Deploy.Deployment
	assignment := current.config.Deploy.Container + "=" + current.image
	_, err := a.run.Run(ctx, "kubectl", "set", "image", resource, assignment, "--namespace", current.config.Deploy.Namespace)
	return err
}

func (a app) validateRollout(ctx context.Context, current *deployment) error {
	resource := "deployment/" + current.config.Deploy.Deployment
	_, err := a.run.Run(ctx, "kubectl", "rollout", "status", resource, "--namespace", current.config.Deploy.Namespace, "--timeout=90s")
	return err
}

func (a app) cleanupWorktree(ctx context.Context, current *deployment) error {
	if current.tempRoot == "" {
		return nil
	}
	var cleanupErr error
	if current.added {
		fmt.Fprintln(a.out, "\nRemovendo Git worktree temporário")
		if _, err := a.run.Run(ctx, "git", "-C", current.repository, "worktree", "remove", "--force", current.worktree); err != nil {
			cleanupErr = err
		} else {
			current.added = false
		}
	}
	if err := os.RemoveAll(current.tempRoot); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}
	current.tempRoot = ""
	return cleanupErr
}

func safeName(value string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, value)
}

func loadedImageReference(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"Loaded image: ", "Loaded image ID: "} {
			if strings.HasPrefix(line, prefix) {
				value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
				if value != "" {
					return value, nil
				}
			}
		}
	}
	return "", fmt.Errorf("docker load não informou a imagem carregada: %q", strings.TrimSpace(output))
}
