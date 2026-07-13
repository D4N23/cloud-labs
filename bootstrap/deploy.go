package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const defaultProjectsConfig = "deploy/projects.json"
const (
	deployTypeContainer             = "container"
	deployTypeStatic                = "static"
	storageTypeS3                   = "s3"
	staticArtifactPath              = "/artifact"
	staticExposureHostSuffix        = ".localhost"
	seaweedfsDefaultAccessKeyID     = "admin"
	seaweedfsDefaultSecretAccessKey = "admin123"
)

var lookPath = exec.LookPath
var s3HTTPClient = &http.Client{Timeout: 30 * time.Second}

var staticContentTypes = map[string]string{
	".css":         "text/css; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".map":         "application/json; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".svg":         "image/svg+xml",
	".wasm":        "application/wasm",
	".webmanifest": "application/manifest+json; charset=utf-8",
}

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
	Type           string            `json:"type"`
	Namespace      string            `json:"namespace,omitempty"`
	Deployment     string            `json:"deployment,omitempty"`
	Container      string            `json:"container,omitempty"`
	Image          string            `json:"image,omitempty"`
	Dockerfile     string            `json:"dockerfile,omitempty"`
	ArtifactTarget string            `json:"artifactTarget,omitempty"`
	Contract       apiContractConfig `json:"contract,omitempty"`
	Storage        storageConfig     `json:"storage,omitempty"`
	Exposure       exposureConfig    `json:"exposure,omitempty"`
}

type apiContractConfig struct {
	OpenAPI string `json:"openapi,omitempty"`
}

type storageConfig struct {
	Type     string `json:"type,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Region   string `json:"region,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
}

type exposureConfig struct {
	Host           string `json:"host,omitempty"`
	Path           string `json:"path,omitempty"`
	Service        string `json:"service,omitempty"`
	ServicePort    int    `json:"servicePort,omitempty"`
	ContainerImage string `json:"containerImage,omitempty"`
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
	loadedImage string
	tempRoot    string
	worktree    string
	artifactDir string
	apiContract *apiContract
	added       bool
}

func (a app) deploy(ctx context.Context, projectName, configPath string) (returnErr error) {
	current, err := a.loadDeployment(ctx, projectName, configPath)
	if err != nil {
		return err
	}
	if err := validateDeployDependencies(current.config.Deploy.Type); err != nil {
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
	if current.image != "" {
		fmt.Fprintf(a.out, "Image: %s\n", current.image)
	} else if current.config.Deploy.Storage.Bucket != "" {
		fmt.Fprintf(a.out, "Bucket: s3://%s\n", current.config.Deploy.Storage.Bucket)
	}

	defer func() {
		if err := a.cleanupWorktree(context.Background(), current); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("cleanup do worktree: %w", err))
		}
	}()

	steps := []step{
		{"Criando Git worktree isolado", func(ctx context.Context) error { return a.createWorktree(ctx, current) }},
	}
	if current.config.Deploy.Type == deployTypeContainer {
		steps = append(steps, step{"Validando contrato OpenAPI", func(ctx context.Context) error { return a.loadAPIContract(current) }})
	}
	steps = append(steps, step{"Buildando com Dagger", func(ctx context.Context) error { return a.runDagger(ctx, current) }})
	if current.config.Deploy.Type == deployTypeContainer {
		steps = append(steps,
			step{"Publicando imagem no registry local", func(ctx context.Context) error { return a.publishImage(ctx, current) }},
			step{"Atualizando Deployment Kubernetes", func(ctx context.Context) error { return a.updateDeployment(ctx, current) }},
			step{"Validando rollout", func(ctx context.Context) error { return a.validateRollout(ctx, current) }},
			step{"Provisionando rotas no Kong", func(ctx context.Context) error { return a.provisionAPIRoutes(ctx, current) }},
			step{"Validando health da API", func(ctx context.Context) error { return a.validateAPIHealth(ctx, current) }},
		)
	}
	if current.config.Deploy.Type == deployTypeStatic {
		steps = append(steps,
			step{"Extraindo artefato estático", func(ctx context.Context) error { return a.extractStaticArtifact(ctx, current) }},
			step{"Publicando artefato no object store", func(ctx context.Context) error { return a.publishStaticArtifact(ctx, current) }},
			step{"Expondo frontend via Traefik", func(ctx context.Context) error { return a.exposeStaticSite(ctx, current) }},
		)
	}
	if err := a.runSteps(ctx, steps); err != nil {
		return err
	}

	if err := a.cleanupWorktree(ctx, current); err != nil {
		return fmt.Errorf("cleanup do worktree: %w", err)
	}

	if current.image != "" {
		fmt.Fprintf(a.out, "\nDeploy concluído.\nImagem: %s\n", current.image)
	} else {
		fmt.Fprintf(a.out, "\nDeploy concluído.\nBucket: s3://%s\nHost: http://%s\n", current.config.Deploy.Storage.Bucket, resolveStaticExposureHost(current))
	}
	return nil
}

func validateDeployDependencies(deployType string) error {
	dependencies := []string{"docker", "git", "dagger"}
	if deployType == deployTypeContainer || deployType == deployTypeStatic {
		dependencies = append(dependencies, "kubectl")
	}
	for _, dependency := range dependencies {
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
	image := ""
	if project.Deploy.Type == deployTypeContainer {
		image = project.Deploy.Image + ":" + tag
	}

	return &deployment{
		name:        projectName,
		config:      project,
		projectPath: projectPath,
		repository:  repository,
		projectRel:  projectRel,
		commit:      commit,
		tag:         tag,
		image:       image,
	}, nil
}

func (a app) loadDefaultStaticDeployment(projectName string) (*deployment, error) {
	configPath := a.path(filepath.FromSlash(defaultProjectsConfig))
	config, err := readProjectsConfig(configPath)
	if err != nil {
		return nil, err
	}
	project, found := config.Projects[projectName]
	if !found {
		return nil, fmt.Errorf("projeto padrão %q não encontrado em %s", projectName, configPath)
	}
	if err := validateProject(projectName, project); err != nil {
		return nil, err
	}
	if project.Deploy.Type != deployTypeStatic {
		return nil, fmt.Errorf("projeto padrão %q deve usar deploy.type %q", projectName, deployTypeStatic)
	}
	projectPath, err := resolveProjectPath(filepath.Dir(configPath), project.Path)
	if err != nil {
		return nil, err
	}
	return &deployment{
		name:        projectName,
		config:      project,
		projectPath: projectPath,
	}, nil
}

func (a app) loadDefaultContainerDeployment(projectName string) (*deployment, error) {
	configPath := a.path(filepath.FromSlash(defaultProjectsConfig))
	config, err := readProjectsConfig(configPath)
	if err != nil {
		return nil, err
	}
	project, found := config.Projects[projectName]
	if !found {
		return nil, fmt.Errorf("projeto padrão %q não encontrado em %s", projectName, configPath)
	}
	if err := validateProject(projectName, project); err != nil {
		return nil, err
	}
	if project.Deploy.Type != deployTypeContainer {
		return nil, fmt.Errorf("projeto padrão %q deve usar deploy.type %q", projectName, deployTypeContainer)
	}
	projectPath, err := resolveProjectPath(filepath.Dir(configPath), project.Path)
	if err != nil {
		return nil, err
	}
	return &deployment{
		name:        projectName,
		config:      project,
		projectPath: projectPath,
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
	switch project.Deploy.Type {
	case deployTypeContainer:
		if project.Deploy.Namespace == "" || project.Deploy.Deployment == "" || project.Deploy.Container == "" || project.Deploy.Image == "" {
			return fmt.Errorf("projeto %q deve definir namespace, deployment, container e image", name)
		}
		if !strings.HasPrefix(project.Deploy.Image, "localhost:"+registryPort+"/") {
			return fmt.Errorf("imagem %q deve usar o registry local localhost:%s", project.Deploy.Image, registryPort)
		}
		if project.Deploy.Contract.OpenAPI == "" {
			return fmt.Errorf("projeto %q deve definir contract.openapi", name)
		}
		if project.Deploy.Exposure.Host == "" || project.Deploy.Exposure.Service == "" || project.Deploy.Exposure.ServicePort <= 0 {
			return fmt.Errorf("projeto %q deve definir exposure.host, exposure.service e exposure.servicePort", name)
		}
		if err := validateAPIConfig(project.Deploy); err != nil {
			return fmt.Errorf("projeto %q: %w", name, err)
		}
	case deployTypeStatic:
		if project.Deploy.ArtifactTarget == "" {
			return fmt.Errorf("projeto %q deve definir artifactTarget", name)
		}
		if project.Deploy.Storage.Type != storageTypeS3 {
			return fmt.Errorf("projeto %q deve definir storage.type como %q", name, storageTypeS3)
		}
		if project.Deploy.Storage.Bucket == "" {
			return fmt.Errorf("projeto %q deve definir storage.bucket", name)
		}
		if project.Deploy.Exposure.Path != "" && !strings.HasPrefix(project.Deploy.Exposure.Path, "/") {
			return fmt.Errorf("projeto %q deve definir exposure.path começando com /", name)
		}
	default:
		return fmt.Errorf("projeto %q usa deploy.type %q; tipos aceitos: %s, %s", name, project.Deploy.Type, deployTypeContainer, deployTypeStatic)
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
	current.artifactDir = filepath.Join(tempRoot, "artifact")
	if _, err := a.run.Run(ctx, "git", "-C", current.repository, "worktree", "add", "--detach", current.worktree, current.commit); err != nil {
		return err
	}
	current.added = true
	if err := a.ensureProjectSource(ctx, current); err != nil {
		return err
	}
	return nil
}

func (a app) ensureProjectSource(ctx context.Context, current *deployment) error {
	_ = ctx
	sourcePath := filepath.Join(current.worktree, current.projectRel)
	if _, err := os.Stat(sourcePath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := copyDir(current.projectPath, sourcePath); err != nil {
		return fmt.Errorf("preparar fonte do projeto %s: %w", current.name, err)
	}
	return nil
}

func (a app) runDagger(ctx context.Context, current *deployment) error {
	contextPath := filepath.Join(current.worktree, current.projectRel)
	imageArchive := filepath.Join(current.tempRoot, "image.tar")
	dockerfile := current.config.Deploy.Dockerfile
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	daggerArgs := []string{
		"dagger", "--progress=plain", "call",
		"-m", a.path("pipeline"),
		"-o", imageArchive,
		"build",
		"--source", contextPath,
		"--dockerfile", dockerfile,
	}
	if current.config.Deploy.ArtifactTarget != "" {
		daggerArgs = append(daggerArgs, "--target", current.config.Deploy.ArtifactTarget)
	}
	_, err := a.run.Run(ctx, daggerArgs[0], daggerArgs[1:]...)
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
	current.loadedImage = loadedImage
	if current.config.Deploy.Type != deployTypeContainer {
		return nil
	}
	_, err = a.run.Run(ctx, "docker", "tag", loadedImage, current.image)
	return err
}

func (a app) buildDefaultStaticArtifact(ctx context.Context, current *deployment) error {
	dockerfile := current.config.Deploy.Dockerfile
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	image := "cloud-labs/" + strings.ToLower(safeName(current.name)) + ":artifact"
	args := []string{"build", "--target", current.config.Deploy.ArtifactTarget, "--file", filepath.Join(current.projectPath, dockerfile), "--tag", image, current.projectPath}
	if _, err := a.run.Run(ctx, "docker", args...); err != nil {
		return err
	}
	current.loadedImage = image
	return nil
}

func (a app) publishImage(ctx context.Context, current *deployment) error {
	_, err := a.run.Run(ctx, "docker", "push", current.image)
	return err
}

func (a app) extractStaticArtifact(ctx context.Context, current *deployment) error {
	if current.loadedImage == "" {
		return errors.New("imagem carregada não informada")
	}
	if err := os.MkdirAll(current.artifactDir, 0o755); err != nil {
		return err
	}
	containerID, err := a.run.Run(ctx, "docker", "create", current.loadedImage)
	if err != nil {
		return err
	}
	containerID = strings.TrimSpace(containerID)
	if containerID == "" {
		return errors.New("docker create não retornou um container ID")
	}
	defer func() {
		_, _ = a.run.Run(context.Background(), "docker", "rm", "-f", containerID)
	}()
	_, err = a.run.Run(ctx, "docker", "cp", containerID+":"+staticArtifactPath+"/.", current.artifactDir)
	return err
}

func (a app) publishStaticArtifact(ctx context.Context, current *deployment) error {
	runtime, err := resolveStaticStorageRuntimeConfig(current.config.Deploy.Storage)
	if err != nil {
		return err
	}
	if err := a.ensureStaticBucket(ctx, runtime, current.config.Deploy.Storage.Bucket); err != nil {
		return err
	}
	if err := a.allowPublicStaticReads(ctx, runtime, current.config.Deploy.Storage.Bucket); err != nil {
		return err
	}
	prefix := strings.Trim(current.config.Deploy.Storage.Prefix, "/")
	if err := filepath.WalkDir(current.artifactDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(current.artifactDir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if prefix != "" {
			key = prefix + "/" + key
		}
		return a.putStaticObject(ctx, runtime, current.config.Deploy.Storage.Bucket, key, path)
	}); err != nil {
		return err
	}
	return nil
}

func (a app) exposeStaticSite(ctx context.Context, current *deployment) error {
	manifest, err := renderStaticExposureManifest(current)
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(current.tempRoot, "static-exposure.yml")
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		return err
	}
	_, err = a.run.Run(ctx, "kubectl", "apply", "-f", manifestPath)
	return err
}

func renderStaticExposureManifest(current *deployment) (string, error) {
	resourceName := strings.ToLower(safeName(current.name))
	host := resolveStaticExposureHost(current)
	pathPrefix := current.config.Deploy.Exposure.Path
	if pathPrefix == "" {
		pathPrefix = "/"
	}
	if !strings.HasPrefix(pathPrefix, "/") {
		return "", fmt.Errorf("projeto %q deve definir exposure.path começando com /", current.name)
	}
	namespace := "storage"
	bucketPath := strings.Trim(current.config.Deploy.Storage.Bucket, "/")
	if prefix := strings.Trim(current.config.Deploy.Storage.Prefix, "/"); prefix != "" {
		bucketPath += "/" + prefix
	}
	rootReplacement := "/" + bucketPath + "/index.html"
	pathRegex := "^" + regexp.QuoteMeta(pathPrefix)
	pathRegex += "/?(.*)$"
	return fmt.Sprintf("apiVersion: traefik.io/v1alpha1\nkind: Middleware\nmetadata:\n  name: %[1]s-static-root\n  namespace: %[2]s\nspec:\n  replacePath:\n    path: %[3]s\n---\napiVersion: traefik.io/v1alpha1\nkind: Middleware\nmetadata:\n  name: %[1]s-static-assets\n  namespace: %[2]s\nspec:\n  replacePathRegex:\n    regex: %[4]s\n    replacement: /%[5]s/$1\n---\napiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: %[1]s-static\n  namespace: %[2]s\nspec:\n  entryPoints:\n    - web\n  routes:\n    - match: Host(`%[6]s`) && Path(`%[7]s`)\n      kind: Rule\n      priority: 100\n      middlewares:\n        - name: %[1]s-static-root\n      services:\n        - name: seaweedfs\n          namespace: storage\n          port: 8333\n    - match: Host(`%[6]s`) && PathPrefix(`%[7]s`)\n      kind: Rule\n      priority: 1\n      middlewares:\n        - name: %[1]s-static-assets\n      services:\n        - name: seaweedfs\n          namespace: storage\n          port: 8333\n", resourceName, namespace, rootReplacement, pathRegex, bucketPath, host, pathPrefix), nil
}

func copyDir(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s não é um diretório", src)
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			mode := d.Type()
			if info, err := d.Info(); err == nil {
				mode = info.Mode()
			}
			return os.MkdirAll(target, mode.Perm())
		}
		if d.Type()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := d.Type()
		if info, err := d.Info(); err == nil {
			mode = info.Mode()
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, mode.Perm())
	})
}

func resolveStaticExposureHost(current *deployment) string {
	host := current.config.Deploy.Exposure.Host
	if host == "" {
		return strings.ToLower(safeName(current.name)) + staticExposureHostSuffix
	}
	return host
}

func (a app) ensureStaticBucket(ctx context.Context, runtime staticStorageRuntime, bucket string) error {
	resp, err := doS3Request(ctx, runtime, http.MethodHead, bucket, "", nil)
	if err == nil && resp != nil && resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		return nil
	}
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		return err
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("verificando bucket %s em %s: status %d", bucket, runtime.Endpoint, resp.StatusCode)
	}
	createResp, err := doS3Request(ctx, runtime, http.MethodPut, bucket, "", nil)
	if err != nil {
		return err
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK && createResp.StatusCode != http.StatusCreated && createResp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(createResp.Body)
		return fmt.Errorf("criando bucket %s: status %d: %s", bucket, createResp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (a app) putStaticObject(ctx context.Context, runtime staticStorageRuntime, bucket, key, sourcePath string) error {
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return err
	}
	headers := make(http.Header)
	headers.Set("Content-Type", staticContentType(key))
	resp, err := doS3RequestWithHeaders(ctx, runtime, http.MethodPut, bucket, key, nil, headers, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("publicando %s em s3://%s/%s: status %d: %s", sourcePath, bucket, key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (a app) allowPublicStaticReads(ctx context.Context, runtime staticStorageRuntime, bucket string) error {
	policy, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{
			{
				"Sid":       "CloudLabsPublicStaticRead",
				"Effect":    "Allow",
				"Principal": "*",
				"Action":    "s3:GetObject",
				"Resource":  "arn:aws:s3:::" + bucket + "/*",
			},
		},
	})
	if err != nil {
		return err
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	resp, err := doS3RequestWithHeaders(ctx, runtime, http.MethodPut, bucket, "", url.Values{"policy": {""}}, headers, policy)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("liberando leitura pública de s3://%s: status %d: %s", bucket, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func doS3Request(ctx context.Context, runtime staticStorageRuntime, method, bucket, key string, body []byte) (*http.Response, error) {
	return doS3RequestWithQuery(ctx, runtime, method, bucket, key, nil, body)
}

func doS3RequestWithQuery(ctx context.Context, runtime staticStorageRuntime, method, bucket, key string, query url.Values, body []byte) (*http.Response, error) {
	return doS3RequestWithHeaders(ctx, runtime, method, bucket, key, query, nil, body)
}

func doS3RequestWithHeaders(ctx context.Context, runtime staticStorageRuntime, method, bucket, key string, query url.Values, headers http.Header, body []byte) (*http.Response, error) {
	u, err := url.Parse(runtime.Endpoint)
	if err != nil {
		return nil, err
	}
	encodedPath := joinS3Path(bucket, key)
	decodedPath, err := url.PathUnescape(encodedPath)
	if err != nil {
		return nil, err
	}
	u.Path = decodedPath
	u.RawPath = encodedPath
	if query != nil {
		u.RawQuery = query.Encode()
	}
	if body == nil {
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body == nil {
		req.Body = http.NoBody
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	payloadHash := sha256Hex(body)
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	host := u.Host
	req.Host = host
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("X-Amz-Date", amzDate)
	if runtime.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", runtime.SessionToken)
	}
	signingKey := signingKey(runtime.SecretAccessKey, dateStamp, runtime.Region, "s3")
	canonicalHeaders, signedHeaders := canonicalS3Headers(req)
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI(encodedPath),
		u.RawQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		dateStamp + "/" + runtime.Region + "/s3/aws4_request",
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+runtime.AccessKeyID+"/"+dateStamp+"/"+runtime.Region+"/s3/aws4_request, SignedHeaders="+signedHeaders+", Signature="+signature)
	return s3HTTPClient.Do(req)
}

func canonicalS3Headers(req *http.Request) (string, string) {
	headers := map[string]string{"host": req.Host}
	for name, values := range req.Header {
		name = strings.ToLower(name)
		if name == "authorization" || name == "host" {
			continue
		}
		headers[name] = strings.Join(strings.Fields(strings.Join(values, ",")), " ")
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonical strings.Builder
	for _, name := range names {
		canonical.WriteString(name)
		canonical.WriteString(":")
		canonical.WriteString(strings.TrimSpace(headers[name]))
		canonical.WriteString("\n")
	}
	return canonical.String(), strings.Join(names, ";")
}

func staticContentType(key string) string {
	extension := strings.ToLower(filepath.Ext(key))
	if contentType, found := staticContentTypes[extension]; found {
		return contentType
	}
	if contentType := mime.TypeByExtension(extension); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

func canonicalURI(rawPath string) string {
	if rawPath == "" {
		return "/"
	}
	if !strings.HasPrefix(rawPath, "/") {
		rawPath = "/" + rawPath
	}
	return rawPath
}

func joinS3Path(bucket, key string) string {
	parts := []string{escapeS3Segment(bucket)}
	if key != "" {
		for _, part := range strings.Split(key, "/") {
			parts = append(parts, escapeS3Segment(part))
		}
	}
	return "/" + strings.Join(parts, "/")
}

func escapeS3Segment(value string) string {
	return strings.ReplaceAll(url.PathEscape(value), "+", "%20")
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func signingKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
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

type staticStorageRuntime struct {
	Endpoint        string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

func resolveStaticStorageRuntimeConfig(storage storageConfig) (staticStorageRuntime, error) {
	endpoint := firstNonEmpty(storage.Endpoint, os.Getenv("CLOUD_LABS_S3_ENDPOINT"), os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("AWS_ENDPOINT_URL"), "http://localhost:8333")
	region := firstNonEmpty(storage.Region, os.Getenv("CLOUD_LABS_S3_REGION"), os.Getenv("AWS_DEFAULT_REGION"), os.Getenv("AWS_REGION"), "us-east-1")
	accessKeyID := firstNonEmpty(os.Getenv("CLOUD_LABS_S3_ACCESS_KEY_ID"), os.Getenv("AWS_ACCESS_KEY_ID"), seaweedfsDefaultAccessKeyID)
	secretAccessKey := firstNonEmpty(os.Getenv("CLOUD_LABS_S3_SECRET_ACCESS_KEY"), os.Getenv("AWS_SECRET_ACCESS_KEY"), seaweedfsDefaultSecretAccessKey)
	return staticStorageRuntime{
		Endpoint:        endpoint,
		Region:          region,
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		SessionToken:    firstNonEmpty(os.Getenv("CLOUD_LABS_S3_SESSION_TOKEN"), os.Getenv("AWS_SESSION_TOKEN")),
	}, nil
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

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
