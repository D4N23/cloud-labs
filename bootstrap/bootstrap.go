package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var dependencies = []string{"docker", "kind", "kubectl", "helm"}

func (a app) check(ctx context.Context) error {
	for _, dependency := range dependencies {
		path, err := exec.LookPath(dependency)
		if err != nil {
			return fmt.Errorf("dependência %q não encontrada no PATH", dependency)
		}
		fmt.Fprintf(a.out, "✓ %-7s %s\n", dependency, path)
	}

	checks := []struct {
		name string
		args []string
	}{
		{"docker", []string{"info"}},
		{"kind", []string{"version"}},
		{"kubectl", []string{"version", "--client"}},
		{"helm", []string{"version", "--short"}},
	}
	for _, check := range checks {
		if _, err := a.run.Run(ctx, check.name, check.args...); err != nil {
			return fmt.Errorf("%s não está disponível: %w", check.name, err)
		}
	}
	return nil
}

func (a app) up(ctx context.Context) error {
	if err := a.runSteps(ctx, a.upSteps()); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "\nCloud Labs está pronto.")
	fmt.Fprintln(a.out, "API: http://api.localhost/health")
	fmt.Fprintln(a.out, "Frontend: http://default-frontend.localhost")
	fmt.Fprintln(a.out, "SeaweedFS S3: http://localhost:8333")
	fmt.Fprintln(a.out, "SeaweedFS Files: http://seaweedfs-files.localhost")
	fmt.Fprintln(a.out, "SeaweedFS Admin: http://seaweedfs-admin.localhost")
	return nil
}

func (a app) upSteps() []step {
	steps := []step{
		{"Validando dependências", a.check},
		{"Criando registry local", a.ensureRegistry},
		{"Criando cluster Kind", a.ensureCluster},
		{"Conectando registry à rede Kind", a.connectRegistry},
		{"Criando namespaces", a.ensureNamespaces},
		{"Configurando repositórios Helm", a.configureHelm},
		{"Instalando Traefik", a.installTraefik},
		{"Instalando SeaweedFS", a.installSeaweedFS},
		{"Instalando Kong", a.installKong},
		{"Instalando Prometheus e Grafana", a.installMonitoring},
		{"Instalando Loki e Alloy", a.installLogs},
		{"Instalando Istio Ambient", a.installIstio},
		{"Aplicando Waypoint e configurações da mesh", a.configureMesh},
		{"Instalando Jaeger e OpenTelemetry Collector", a.installTracing},
		{"Buildando e instalando default-service", a.installDefaultService},
		{"Publicando default-frontend", a.installDefaultFrontend},
	}
	return steps
}

func (a app) ensureRegistry(ctx context.Context) error {
	state, err := a.run.Run(ctx, "docker", "inspect", "--format", "{{.State.Running}}", registryName)
	if err == nil {
		if strings.TrimSpace(state) == "true" {
			return nil
		}
		_, err = a.run.Run(ctx, "docker", "start", registryName)
		return err
	}
	_, err = a.run.Run(ctx, "docker", "run", "-d", "--restart=always", "-p", registryPort+":5000", "--name", registryName, "registry:2")
	return err
}

func (a app) ensureCluster(ctx context.Context) error {
	clusters, err := a.run.Run(ctx, "kind", "get", "clusters")
	if err != nil {
		return err
	}
	if !containsLine(clusters, clusterName) {
		if _, err := a.run.Run(ctx, "kind", "create", "cluster", "--config", a.path("platform", "kind", "cloudlabs.yml")); err != nil {
			return err
		}
	}
	if _, err := a.run.Run(ctx, "kubectl", "config", "use-context", "kind-"+clusterName); err != nil {
		return err
	}
	return nil
}

func (a app) connectRegistry(ctx context.Context) error {
	output, err := a.run.Run(ctx, "docker", "inspect", "--format", "{{json .NetworkSettings.Networks}}", registryName)
	if err != nil {
		return err
	}
	networks := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &networks); err != nil {
		return fmt.Errorf("não foi possível ler as redes do registry: %w", err)
	}
	if _, connected := networks["kind"]; connected {
		return nil
	}
	_, err = a.run.Run(ctx, "docker", "network", "connect", "kind", registryName)
	return err
}

func (a app) ensureNamespaces(ctx context.Context) error {
	for _, namespace := range []string{"platform", "gateway", "monitoring", "istio-system", "applications", "storage"} {
		if _, err := a.run.Run(ctx, "kubectl", "get", "namespace", namespace); err == nil {
			continue
		}
		if _, err := a.run.Run(ctx, "kubectl", "create", "namespace", namespace); err != nil {
			return err
		}
	}
	return nil
}

func (a app) configureHelm(ctx context.Context) error {
	repositories := [][2]string{
		{"kong", "https://charts.konghq.com"},
		{"bitnami", "https://charts.bitnami.com/bitnami"},
		{"prometheus-community", "https://prometheus-community.github.io/helm-charts"},
		{"grafana", "https://grafana.github.io/helm-charts"},
		{"grafana-community", "https://grafana-community.github.io/helm-charts"},
		{"jaegertracing", "https://jaegertracing.github.io/helm-charts"},
		{"open-telemetry", "https://open-telemetry.github.io/opentelemetry-helm-charts"},
		{"traefik", "https://traefik.github.io/charts"},
		{"istio", "https://istio-release.storage.googleapis.com/charts"},
	}
	for _, repository := range repositories {
		if _, err := a.run.Run(ctx, "helm", "repo", "add", repository[0], repository[1], "--force-update"); err != nil {
			return err
		}
	}
	_, err := a.run.Run(ctx, "helm", "repo", "update")
	return err
}

func (a app) helm(ctx context.Context, release, chart, namespace, values string, extra ...string) error {
	args := []string{"upgrade", "--install", release, chart, "--namespace", namespace, "--create-namespace"}
	if values != "" {
		args = append(args, "--values", a.path(filepath.FromSlash(values)))
	}
	args = append(args, extra...)
	_, err := a.run.Run(ctx, "helm", args...)
	return err
}

func (a app) apply(ctx context.Context, files ...string) error {
	for _, file := range files {
		if _, err := a.run.Run(ctx, "kubectl", "apply", "-f", a.path(filepath.FromSlash(file))); err != nil {
			return err
		}
	}
	return nil
}

func (a app) installTraefik(ctx context.Context) error {
	return a.helm(ctx, "traefik", "traefik/traefik", "platform", "platform/traefik/values.yml")
}

func (a app) installKong(ctx context.Context) error {
	if err := a.helm(ctx, "kong", "kong/ingress", "gateway", "platform/gateway/values.yml"); err != nil {
		return err
	}
	return a.apply(ctx, "platform/gateway/traefik-ingress.yml")
}

func (a app) installMonitoring(ctx context.Context) error {
	return a.helm(ctx, "monitoring", "prometheus-community/kube-prometheus-stack", "monitoring", "platform/monitoring/prometheus-grafana-values.yml")
}

func (a app) installLogs(ctx context.Context) error {
	if err := a.helm(ctx, "loki", "grafana-community/loki", "monitoring", "platform/monitoring/loki-values.yml"); err != nil {
		return err
	}
	return a.helm(ctx, "k8s-monitoring", "grafana/k8s-monitoring", "monitoring", "platform/monitoring/alloy-values.yml")
}

func (a app) installIstio(ctx context.Context) error {
	if err := a.helm(ctx, "istio-base", "istio/base", "istio-system", "", "--version", istioVersion); err != nil {
		return err
	}
	if _, err := a.run.Run(ctx, "kubectl", "get", "crd", "gateways.gateway.networking.k8s.io"); err != nil {
		if _, err := a.run.Run(ctx, "kubectl", "apply", "--server-side", "-f", gatewayAPI); err != nil {
			return err
		}
	}
	if err := a.helm(ctx, "istiod", "istio/istiod", "istio-system", "platform/mesh/istiod-values.yml", "--version", istioVersion, "--set", "profile=ambient"); err != nil {
		return err
	}
	if err := a.helm(ctx, "istio-cni", "istio/cni", "istio-system", "", "--version", istioVersion, "--set", "profile=ambient"); err != nil {
		return err
	}
	return a.helm(ctx, "ztunnel", "istio/ztunnel", "istio-system", "", "--version", istioVersion)
}

func (a app) configureMesh(ctx context.Context) error {
	if _, err := a.run.Run(ctx, "kubectl", "label", "namespace", "applications", "istio.io/dataplane-mode=ambient", "istio.io/use-waypoint=waypoint", "--overwrite"); err != nil {
		return err
	}
	return a.apply(ctx,
		"platform/mesh/applications-waypoint.yml",
		"platform/mesh/applications-telemetry.yml",
		"platform/monitoring/istio-waypoint-podmonitor.yml",
	)
}

func (a app) installTracing(ctx context.Context) error {
	if err := a.helm(ctx, "jaeger", "jaegertracing/jaeger", "monitoring", "platform/monitoring/jaeger-values.yml"); err != nil {
		return err
	}
	if err := a.helm(ctx, "opentelemetry-collector", "open-telemetry/opentelemetry-collector", "monitoring", "platform/monitoring/opentelemetry-values.yml"); err != nil {
		return err
	}
	return a.apply(ctx, "platform/monitoring/traefik-ingress.yml")
}

func (a app) installSeaweedFS(ctx context.Context) error {
	return a.apply(ctx, "platform/storage/seaweedfs.yml")
}

func (a app) installDefaultService(ctx context.Context) error {
	current, err := a.loadDefaultContainerDeployment("default-service")
	if err != nil {
		return err
	}
	tempRoot, err := os.MkdirTemp("", "cloud-labs-"+safeName(current.name)+"-")
	if err != nil {
		return err
	}
	current.tempRoot = tempRoot
	defer os.RemoveAll(tempRoot)
	if err := a.loadAPIContract(current); err != nil {
		return err
	}

	image := "localhost:" + registryPort + "/default-service:v1"
	if _, err := a.run.Run(ctx, "docker", "build", "-t", image, a.path(defaultServiceRoot)); err != nil {
		return err
	}
	if _, err := a.run.Run(ctx, "docker", "push", image); err != nil {
		return err
	}
	if err := a.apply(ctx,
		filepath.Join(defaultServiceRoot, "k8s", "service.yml"),
		filepath.Join(defaultServiceRoot, "k8s", "deployment.yml"),
	); err != nil {
		return err
	}
	if _, err := a.run.Run(ctx, "kubectl", "delete", "ingress", "default-service", "--namespace", "applications", "--ignore-not-found"); err != nil {
		return err
	}
	if err := a.validateRollout(ctx, current); err != nil {
		return err
	}
	if err := a.provisionAPIRoutes(ctx, current); err != nil {
		return err
	}
	return a.validateAPIHealth(ctx, current)
}

func (a app) installDefaultFrontend(ctx context.Context) error {
	current, err := a.loadDefaultStaticDeployment(defaultFrontendProject)
	if err != nil {
		return err
	}
	tempRoot, err := os.MkdirTemp("", "cloud-labs-"+safeName(current.name)+"-")
	if err != nil {
		return err
	}
	current.tempRoot = tempRoot
	current.artifactDir = filepath.Join(tempRoot, "artifact")
	defer os.RemoveAll(tempRoot)

	steps := []step{
		{"Buildando artefato estático", func(ctx context.Context) error { return a.buildDefaultStaticArtifact(ctx, current) }},
		{"Extraindo artefato estático", func(ctx context.Context) error { return a.extractStaticArtifact(ctx, current) }},
		{"Publicando artefato no object store", func(ctx context.Context) error { return a.publishStaticArtifact(ctx, current) }},
		{"Expondo frontend via Traefik", func(ctx context.Context) error { return a.exposeStaticSite(ctx, current) }},
	}
	return a.runSteps(ctx, steps)
}

func (a app) down(ctx context.Context) error {
	var failures []error
	clusters, err := a.run.Run(ctx, "kind", "get", "clusters")
	if err != nil {
		failures = append(failures, err)
	} else if containsLine(clusters, clusterName) {
		if _, err := a.run.Run(ctx, "kind", "delete", "cluster", "--name", clusterName); err != nil {
			failures = append(failures, err)
		}
	}
	if _, err := a.run.Run(ctx, "docker", "inspect", registryName); err == nil {
		if _, err := a.run.Run(ctx, "docker", "rm", "-f", registryName); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func containsLine(output, expected string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == expected {
			return true
		}
	}
	return false
}
