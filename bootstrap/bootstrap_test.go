package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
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

func TestUpInstallsTraefikBeforeSeaweedFSAndFrontend(t *testing.T) {
	a := app{}
	steps := a.upSteps()
	if len(steps) == 0 {
		t.Fatal("up must define bootstrap steps")
	}
	if got := steps[len(steps)-1].name; got != "Publicando default-frontend" {
		t.Fatalf("last up step = %q, want default frontend deployment", got)
	}
	indexes := map[string]int{}
	for index, step := range steps {
		indexes[step.name] = index
	}
	for _, name := range []string{"Instalando Traefik", "Instalando SeaweedFS", "Publicando default-frontend"} {
		if _, found := indexes[name]; !found {
			t.Fatalf("up step %q not found", name)
		}
	}
	if indexes["Instalando Traefik"] >= indexes["Instalando SeaweedFS"] {
		t.Fatal("up must install Traefik CRDs before applying the SeaweedFS IngressRoute")
	}
	if indexes["Instalando SeaweedFS"] >= indexes["Publicando default-frontend"] {
		t.Fatal("up must install SeaweedFS before publishing the default frontend")
	}
}

func TestBuildDefaultStaticArtifactUsesDockerTarget(t *testing.T) {
	runner := &fakeRunner{}
	a := app{run: runner, out: io.Discard}
	current := &deployment{
		name:        "default-frontend",
		projectPath: "/cloud-labs/default-apps/frontend",
		config: projectConfig{Deploy: deployConfig{
			Type:           deployTypeStatic,
			Dockerfile:     "Dockerfile",
			ArtifactTarget: "artifact",
		}},
	}

	if err := a.buildDefaultStaticArtifact(context.Background(), current); err != nil {
		t.Fatalf("buildDefaultStaticArtifact returned an error: %v", err)
	}
	if len(runner.commands) != 1 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	want := []string{"build", "--target", "artifact", "--file", "/cloud-labs/default-apps/frontend/Dockerfile", "--tag", "cloud-labs/default-frontend:artifact", "/cloud-labs/default-apps/frontend"}
	if !reflect.DeepEqual(runner.commands[0].args, want) {
		t.Fatalf("docker args = %#v, want %#v", runner.commands[0].args, want)
	}
	if current.loadedImage != "cloud-labs/default-frontend:artifact" {
		t.Fatalf("loaded image = %q", current.loadedImage)
	}
}

func TestLoadedImageReference(t *testing.T) {
	tests := []struct {
		output string
		want   string
	}{
		{"Loaded image: example:v1\n", "example:v1"},
		{"Loaded image ID: sha256:abc123\n", "sha256:abc123"},
	}
	for _, test := range tests {
		got, err := loadedImageReference(test.output)
		if err != nil {
			t.Fatalf("loadedImageReference(%q): %v", test.output, err)
		}
		if got != test.want {
			t.Fatalf("loadedImageReference(%q) = %q, want %q", test.output, got, test.want)
		}
	}
}

func TestRunDaggerBuildsLoadsAndTagsImage(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{},
		{output: "Loaded image ID: sha256:abc123\n"},
		{},
	}}
	a := app{root: "/cloud-labs", run: runner, out: io.Discard}
	current := &deployment{
		config:     projectConfig{Deploy: deployConfig{Type: deployTypeContainer, Dockerfile: "Dockerfile"}},
		projectRel: "service",
		worktree:   "/tmp/worktree",
		tempRoot:   "/tmp/deploy",
		image:      "localhost:5001/service:a84f27c",
	}

	if err := a.runDagger(context.Background(), current); err != nil {
		t.Fatalf("runDagger returned an error: %v", err)
	}
	if len(runner.commands) != 3 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	wantTag := []string{"tag", "sha256:abc123", "localhost:5001/service:a84f27c"}
	if !reflect.DeepEqual(runner.commands[2].args, wantTag) {
		t.Fatalf("docker tag args = %#v, want %#v", runner.commands[2].args, wantTag)
	}
}

func TestRunDaggerBuildsStaticArtifactTarget(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{},
		{output: "Loaded image: example:latest\n"},
	}}
	a := app{root: "/cloud-labs", run: runner, out: io.Discard}
	current := &deployment{
		config: projectConfig{Deploy: deployConfig{
			Type:           deployTypeStatic,
			Dockerfile:     "Dockerfile",
			ArtifactTarget: "artifact",
		}},
		projectRel: "frontend",
		worktree:   "/tmp/worktree",
		tempRoot:   "/tmp/deploy",
	}

	if err := a.runDagger(context.Background(), current); err != nil {
		t.Fatalf("runDagger returned an error: %v", err)
	}
	if len(runner.commands) != 2 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	foundTarget := false
	for i, arg := range runner.commands[0].args {
		if arg == "--target" {
			foundTarget = i+1 < len(runner.commands[0].args) && runner.commands[0].args[i+1] == "artifact"
		}
	}
	if !foundTarget {
		t.Fatalf("dagger args = %#v, expected --target artifact", runner.commands[0].args)
	}
	if current.loadedImage != "example:latest" {
		t.Fatalf("loaded image = %q, want %q", current.loadedImage, "example:latest")
	}
}

func TestEnsureProjectSourceCopiesMissingDirectoryIntoWorktree(t *testing.T) {
	source := t.TempDir()
	nested := filepath.Join(source, "default-apps", "frontend")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "index.html"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	current := &deployment{
		projectPath: nested,
		worktree:    filepath.Join(t.TempDir(), "worktree"),
		projectRel:  filepath.Join("default-apps", "frontend"),
	}
	a := app{out: io.Discard}

	if err := os.MkdirAll(current.worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureProjectSource(context.Background(), current); err != nil {
		t.Fatalf("ensureProjectSource returned an error: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(current.worktree, "default-apps", "frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hello" {
		t.Fatalf("copied content = %q, want %q", string(content), "hello")
	}
}

func TestExtractStaticArtifactCopiesAndCleansContainer(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{{output: "container-id\n"}, {}, {}}}
	a := app{run: runner, out: io.Discard}
	current := &deployment{
		loadedImage: "example:latest",
		tempRoot:    t.TempDir(),
		artifactDir: filepath.Join(t.TempDir(), "artifact"),
	}

	if err := a.extractStaticArtifact(context.Background(), current); err != nil {
		t.Fatalf("extractStaticArtifact returned an error: %v", err)
	}
	if len(runner.commands) != 3 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	if runner.commands[1].name != "docker" || runner.commands[1].args[0] != "cp" {
		t.Fatalf("expected docker cp command, got %#v", runner.commands[1])
	}
}

func TestPublishStaticArtifactUsesLocalS3Requests(t *testing.T) {
	var calls []struct {
		method string
		path   string
		query  string
		mime   string
		auth   string
		body   string
	}
	oldClient := s3HTTPClient
	s3HTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		payload, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		calls = append(calls, struct {
			method string
			path   string
			query  string
			mime   string
			auth   string
			body   string
		}{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, mime: r.Header.Get("Content-Type"), auth: r.Header.Get("Authorization"), body: string(payload)})
		status := http.StatusOK
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/default-frontend":
			status = http.StatusNotFound
		case r.Method == http.MethodPut && r.URL.Path == "/default-frontend" && r.URL.RawQuery == "policy=":
			status = http.StatusOK
		case r.Method == http.MethodPut && r.URL.Path == "/default-frontend":
			status = http.StatusCreated
		case r.Method == http.MethodPut && r.URL.Path == "/default-frontend/index.html":
			status = http.StatusOK
		}
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})}
	t.Cleanup(func() { s3HTTPClient = oldClient })

	artifactDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(artifactDir, "index.html"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUD_LABS_S3_ENDPOINT", "http://example.invalid")
	t.Setenv("CLOUD_LABS_S3_ACCESS_KEY_ID", "test-key")
	t.Setenv("CLOUD_LABS_S3_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("CLOUD_LABS_S3_REGION", "us-east-1")

	a := app{out: io.Discard}
	current := &deployment{
		artifactDir: artifactDir,
		config: projectConfig{Deploy: deployConfig{
			Type: deployTypeStatic,
			Storage: storageConfig{
				Type:   storageTypeS3,
				Bucket: "default-frontend",
			},
		}},
	}

	if err := a.publishStaticArtifact(context.Background(), current); err != nil {
		t.Fatalf("publishStaticArtifact returned an error: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("calls = %#v", calls)
	}
	if calls[0].method != http.MethodHead || calls[0].path != "/default-frontend" {
		t.Fatalf("first call = %#v, want HEAD /default-frontend", calls[0])
	}
	if calls[1].method != http.MethodPut || calls[1].path != "/default-frontend" {
		t.Fatalf("second call = %#v, want PUT /default-frontend", calls[1])
	}
	if calls[2].method != http.MethodPut || calls[2].path != "/default-frontend" || calls[2].query != "policy=" {
		t.Fatalf("third call = %#v, want PUT /default-frontend?policy=", calls[2])
	}
	var policy map[string]any
	if err := json.Unmarshal([]byte(calls[2].body), &policy); err != nil {
		t.Fatalf("public policy is not valid JSON: %v", err)
	}
	if calls[3].method != http.MethodPut || calls[3].path != "/default-frontend/index.html" || calls[3].mime != "text/html; charset=utf-8" || calls[3].body != "hello" {
		t.Fatalf("fourth call = %#v, want PUT /default-frontend/index.html with hello", calls[3])
	}
	if !strings.Contains(calls[3].auth, "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("object upload does not sign Content-Type: %q", calls[3].auth)
	}
}

func TestStaticContentType(t *testing.T) {
	tests := map[string]string{
		"assets/app.js":      "text/javascript; charset=utf-8",
		"assets/app.css":     "text/css; charset=utf-8",
		"assets/module.wasm": "application/wasm",
		"asset.unknown":      "application/octet-stream",
	}
	for key, want := range tests {
		if got := staticContentType(key); got != want {
			t.Errorf("staticContentType(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestExposeStaticSiteAppliesManifestWithTraefikIngress(t *testing.T) {
	runner := &fakeRunner{}
	a := app{run: runner, out: io.Discard}
	current := &deployment{
		name:     "default-frontend",
		tempRoot: t.TempDir(),
		config: projectConfig{Deploy: deployConfig{
			Type: deployTypeStatic,
			Storage: storageConfig{
				Bucket: "default-frontend",
			},
			Exposure: exposureConfig{
				Host: "default-frontend.localhost",
				Path: "/",
			},
		}},
	}

	if err := a.exposeStaticSite(context.Background(), current); err != nil {
		t.Fatalf("exposeStaticSite returned an error: %v", err)
	}
	if len(runner.commands) != 1 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	args := runner.commands[0].args
	if !reflect.DeepEqual(args[:3], []string{"apply", "-f", args[2]}) {
		t.Fatalf("unexpected kubectl args: %#v", args)
	}
	content, err := os.ReadFile(args[2])
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	manifest := string(content)
	for _, expected := range []string{"default-frontend.localhost", "traefik.io/v1alpha1", "kind: Middleware", "kind: IngressRoute", "replacePathRegex", "seaweedfs"} {
		if !strings.Contains(manifest, expected) {
			t.Fatalf("manifest missing %q:\n%s", expected, manifest)
		}
	}
}

func TestFindRootFromChildDirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"platform/kind/cloudlabs.yml", "platform/gateway/values.yml", "platform/storage/seaweedfs.yml", "pipeline/main.go"} {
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

func TestResolveStaticStorageRuntimeConfigDefaultsToLocalhostAndSeaweedFSCreds(t *testing.T) {
	t.Setenv("CLOUD_LABS_S3_ENDPOINT", "")
	t.Setenv("CLOUD_LABS_S3_ACCESS_KEY_ID", "")
	t.Setenv("CLOUD_LABS_S3_SECRET_ACCESS_KEY", "")
	t.Setenv("CLOUD_LABS_S3_REGION", "")

	runtime, err := resolveStaticStorageRuntimeConfig(storageConfig{})
	if err != nil {
		t.Fatalf("resolveStaticStorageRuntimeConfig returned an error: %v", err)
	}
	if runtime.Endpoint != "http://localhost:8333" {
		t.Fatalf("endpoint = %q, want localhost default", runtime.Endpoint)
	}
	if runtime.AccessKeyID != "admin" {
		t.Fatalf("accessKeyID = %q, want SeaweedFS default", runtime.AccessKeyID)
	}
	if runtime.SecretAccessKey != "admin123" {
		t.Fatalf("secretAccessKey = %q, want SeaweedFS default", runtime.SecretAccessKey)
	}
}

func TestReadAPIContractRequiresPublicHealthAndExtractsMethods(t *testing.T) {
	contractPath := filepath.Join(t.TempDir(), "swagger.json")
	content := `{
  "openapi": "3.0.3",
  "info": {"title": "Customers", "version": "1.0.0"},
  "paths": {
    "/health": {"get": {"responses": {"200": {"description": "ok"}}}},
    "/customers/{id}": {
      "get": {"responses": {"200": {"description": "ok"}}},
      "delete": {"x-cloud-labs-expose": false, "responses": {"204": {"description": "removed"}}}
    }
  }
}`
	if err := os.WriteFile(contractPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	contract, err := readAPIContract(contractPath)
	if err != nil {
		t.Fatalf("readAPIContract returned an error: %v", err)
	}
	if len(contract.Routes) != 2 {
		t.Fatalf("routes = %#v, want 2", contract.Routes)
	}
	if got := contract.Routes[0]; got.Path != "/customers/{id}" || !reflect.DeepEqual(got.Methods, []string{"GET"}) {
		t.Fatalf("first route = %#v", got)
	}
}

func TestReadAPIContractRejectsMissingHealth(t *testing.T) {
	contractPath := filepath.Join(t.TempDir(), "swagger.json")
	content := `{
  "openapi": "3.1.0",
  "info": {"title": "Customers", "version": "1.0.0"},
  "paths": {
    "/customers": {"get": {"responses": {"200": {"description": "ok"}}}}
  }
}`
	if err := os.WriteFile(contractPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := readAPIContract(contractPath)
	if err == nil || !strings.Contains(err.Error(), "GET /health") {
		t.Fatalf("error = %v, want mandatory health error", err)
	}
}

func TestRenderAPIRoutesManifestUsesKongMethodsAndRegexPaths(t *testing.T) {
	current := &deployment{
		name: "customers",
		config: projectConfig{Deploy: deployConfig{
			Namespace: "applications",
			Exposure: exposureConfig{
				Host:        "customers.api.localhost",
				Service:     "customers",
				ServicePort: 80,
			},
		}},
		apiContract: &apiContract{Routes: []apiRoute{
			{Path: "/health", Methods: []string{"GET"}},
			{Path: "/customers/{id}", Methods: []string{"GET", "DELETE"}},
		}},
	}

	manifest, names, err := renderAPIRoutesManifest(current)
	if err != nil {
		t.Fatalf("renderAPIRoutesManifest returned an error: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("desired names = %#v, want 2", names)
	}
	text := string(manifest)
	for _, expected := range []string{
		`"konghq.com/methods": "GET,DELETE"`,
		`"path": "/~^/customers/[^/]+$"`,
		`"pathType": "ImplementationSpecific"`,
		`"host": "customers.api.localhost"`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("manifest missing %q:\n%s", expected, text)
		}
	}
}

func TestProvisionAPIRoutesAppliesBeforeRemovingStaleRoutes(t *testing.T) {
	runner := &fakeRunner{responses: []fakeResponse{
		{},
		{output: "customers-route-old\n"},
		{},
	}}
	a := app{run: runner, out: io.Discard}
	current := &deployment{
		name:     "customers",
		tempRoot: t.TempDir(),
		config: projectConfig{Deploy: deployConfig{
			Namespace: "applications",
			Exposure:  exposureConfig{Host: "customers.api.localhost", Service: "customers", ServicePort: 80},
		}},
		apiContract: &apiContract{Routes: []apiRoute{{Path: "/health", Methods: []string{"GET"}}}},
	}

	if err := a.provisionAPIRoutes(context.Background(), current); err != nil {
		t.Fatalf("provisionAPIRoutes returned an error: %v", err)
	}
	if len(runner.commands) != 3 {
		t.Fatalf("commands = %#v", runner.commands)
	}
	if !reflect.DeepEqual(runner.commands[0].args[:2], []string{"apply", "-f"}) {
		t.Fatalf("first command = %#v, want kubectl apply", runner.commands[0])
	}
	if runner.commands[2].args[0] != "delete" || runner.commands[2].args[2] != "customers-route-old" {
		t.Fatalf("stale route command = %#v", runner.commands[2])
	}
}

func TestValidateAPIHealthRequiresHTTP200(t *testing.T) {
	oldClient := apiHealthHTTPClient
	var requestedURL string
	apiHealthHTTPClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requestedURL = r.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"status":"UP"}`)),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})}
	t.Cleanup(func() { apiHealthHTTPClient = oldClient })

	a := app{out: io.Discard}
	current := &deployment{config: projectConfig{Deploy: deployConfig{Exposure: exposureConfig{Host: "customers.api.localhost"}}}}
	if err := a.validateAPIHealth(context.Background(), current); err != nil {
		t.Fatalf("validateAPIHealth returned an error: %v", err)
	}
	if requestedURL != "http://customers.api.localhost/health" {
		t.Fatalf("requested URL = %q", requestedURL)
	}
}
